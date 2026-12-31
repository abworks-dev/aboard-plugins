// Package workspaces distributes data-free workspace template definitions and
// strict schema/digest validation independent of Host internals.
package workspaces

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

//go:embed *.json
var Assets embed.FS

const IndexFormat = "aboard.workspace-templates.v1"

var (
	ErrInvalidTemplate = errors.New("invalid workspace template definition")
	ErrInvalidIndex    = errors.New("invalid workspace template catalog index")

	entryNameRe = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,79}$`)
	uuidRe      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	versionRe   = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
	digestRe    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Workflow matches Host's composition.Workflow field order and validation rules.
type Workflow struct {
	KnowledgeProvider string   `json:"knowledgeProvider"`
	Steps             []string `json:"steps"`
	Excerpts          int64    `json:"excerpts"`
}

func (w *Workflow) Clone() *Workflow {
	if w == nil {
		return nil
	}
	cp := *w
	cp.Steps = slices.Clone(w.Steps)
	return &cp
}

// Entry matches Host's composition.Entry serialized field order so canonical
// SHA-256 digests stay byte-identical to existing ordinary_genesis records.
type Entry struct {
	ID       string    `json:"id"`
	Label    string    `json:"label"`
	Provider string    `json:"provider"`
	Contract string    `json:"contract"`
	Requires []string  `json:"requires"`
	Workflow *Workflow `json:"workflow,omitempty"`
}

// Definition matches Host's worktemplates.Definition exact field order.
type Definition struct {
	Key     string          `json:"key"`
	ID      string          `json:"id"`
	Version string          `json:"version"`
	Title   string          `json:"title"`
	Entries []Entry         `json:"entries"`
	Bundle  *TemplateBundle `json:"bundle,omitempty"`
}

type IndexEntry struct {
	Key           string   `json:"key"`
	ID            string   `json:"id"`
	Version       string   `json:"version"`
	Title         string   `json:"title"`
	File          string   `json:"file"`
	ContentDigest string   `json:"contentDigest"`
	Purpose       string   `json:"purpose"`
	EntryLabels   []string `json:"entryLabels"`
}

type CatalogIndex struct {
	Format    string       `json:"format"`
	Templates []IndexEntry `json:"templates"`
}

// ContentDigest computes the frozen canonical SHA-256 over compact UTF-8 JSON.
func (d Definition) ContentDigest() (string, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func (d Definition) EntryLabels() []string {
	labels := make([]string, len(d.Entries))
	for i, e := range d.Entries {
		labels[i] = e.Label
	}
	return labels
}

func (d Definition) Clone() Definition {
	entries := make([]Entry, len(d.Entries))
	for i, e := range d.Entries {
		e.Workflow = e.Workflow.Clone()
		e.Requires = append([]string{}, e.Requires...)
		entries[i] = e
	}
	d.Entries = entries
	d.Bundle = d.Bundle.Clone()
	return d
}

// ParseDefinition strictly decodes and validates a single workspace template JSON file.
func ParseDefinition(filename string, raw []byte) (Definition, error) {
	if err := validateStrictJSON(raw, maxTemplateJSONBytes); err != nil {
		return Definition{}, ErrInvalidTemplate
	}
	var d Definition
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return Definition{}, ErrInvalidTemplate
	}
	if _, err := dec.Token(); err != io.EOF {
		return Definition{}, ErrInvalidTemplate
	}
	if filename != "" && d.Key+".json" != filename {
		return Definition{}, ErrInvalidTemplate
	}
	if err := ValidateDefinition(d); err != nil {
		return Definition{}, err
	}
	return d, nil
}

func ValidateDefinition(d Definition) error {
	if !entryNameRe.MatchString(d.Key) || !uuidRe.MatchString(d.ID) || !versionRe.MatchString(d.Version) {
		return ErrInvalidTemplate
	}
	if !validLabel(d.Title) || d.Entries == nil {
		return ErrInvalidTemplate
	}
	if err := ValidateEntries(d.Entries); err != nil {
		return err
	}
	return ValidateBundle(d.Bundle)
}

func validLabel(s string) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= 80 && strings.IndexFunc(s, unicode.IsControl) < 0
}

// ValidateEntries mirrors Host's composition.Validate rules (bounded count,
// unique IDs, regex bounds, valid labels, acyclic requires, valid workflows).
func ValidateEntries(entries []Entry) error {
	if len(entries) > 64 {
		return ErrInvalidTemplate
	}
	byID := make(map[string]Entry, len(entries))
	for _, e := range entries {
		if _, dup := byID[e.ID]; dup {
			return ErrInvalidTemplate
		}
		if e.Requires == nil {
			return ErrInvalidTemplate
		}
		byID[e.ID] = e
	}
	seen := make(map[string]bool, len(entries))
	var visit func(string) bool
	visit = func(id string) bool {
		if done, ok := seen[id]; ok {
			return done
		}
		e, ok := byID[id]
		if !ok || !e.validWorkflow(byID) || !entryNameRe.MatchString(id) || !entryNameRe.MatchString(e.Provider) || !entryNameRe.MatchString(e.Contract) || !validLabel(e.Label) || len(e.Requires) > 32 {
			return false
		}
		seen[id] = false
		deps := make(map[string]bool, len(e.Requires))
		for _, dep := range e.Requires {
			if deps[dep] || !visit(dep) {
				return false
			}
			deps[dep] = true
		}
		seen[id] = true
		return true
	}
	for id := range byID {
		if !visit(id) {
			return ErrInvalidTemplate
		}
	}
	return nil
}

func (e Entry) validWorkflow(entries map[string]Entry) bool {
	w := e.Workflow
	if w == nil {
		return true
	}
	k, ok := entries["knowledge"]
	if !ok || e.ID != "workflow" || e.Provider != "local.research" || e.Contract != "workflow.research.v1" ||
		!slices.Equal(e.Requires, []string{"knowledge"}) || k.Contract != "knowledge.sources.v1" ||
		k.Provider != w.KnowledgeProvider || !entryNameRe.MatchString(k.Provider) ||
		w.Excerpts < 1 || w.Excerpts > 3 || len(w.Steps) < 2 || len(w.Steps) > 6 ||
		w.Steps[0] != "retrieve" || w.Steps[len(w.Steps)-1] != "extract" {
		return false
	}
	for i, step := range w.Steps[1 : len(w.Steps)-1] {
		if (step != "body-match" && step != "title-match" && step != "input-order" && step != "deduplicate") || slices.Contains(w.Steps[:i+1], step) {
			return false
		}
	}
	return true
}

// LoadCatalog loads and validates all embedded templates against index.json.
func LoadCatalog() (CatalogIndex, []Definition, error) {
	rawIndex, err := Assets.ReadFile("index.json")
	if err != nil {
		return CatalogIndex{}, nil, err
	}
	if err := validateStrictJSON(rawIndex, 64<<10); err != nil {
		return CatalogIndex{}, nil, ErrInvalidIndex
	}
	var idx CatalogIndex
	dec := json.NewDecoder(bytes.NewReader(rawIndex))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&idx); err != nil {
		return CatalogIndex{}, nil, ErrInvalidIndex
	}
	if _, err := dec.Token(); err != io.EOF {
		return CatalogIndex{}, nil, ErrInvalidIndex
	}
	if idx.Format != IndexFormat || idx.Templates == nil {
		return CatalogIndex{}, nil, ErrInvalidIndex
	}

	dirEntries, err := Assets.ReadDir(".")
	if err != nil {
		return CatalogIndex{}, nil, err
	}
	templateFiles := map[string]bool{}
	for _, de := range dirEntries {
		if de.IsDir() || de.Name() == "index.json" || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		templateFiles[de.Name()] = true
	}

	seenIdentity := map[string]bool{}
	seenKeys := map[string]bool{}
	defs := make([]Definition, 0, len(idx.Templates))
	for _, item := range idx.Templates {
		if !entryNameRe.MatchString(item.Key) || seenKeys[item.Key] || item.File != item.Key+".json" || !templateFiles[item.File] || !digestRe.MatchString(item.ContentDigest) || !validLabel(item.Purpose) || item.EntryLabels == nil {
			return CatalogIndex{}, nil, ErrInvalidIndex
		}
		seenKeys[item.Key] = true
		delete(templateFiles, item.File)

		rawDef, err := Assets.ReadFile(item.File)
		if err != nil {
			return CatalogIndex{}, nil, err
		}
		def, err := ParseDefinition(item.File, rawDef)
		if err != nil {
			return CatalogIndex{}, nil, err
		}
		identity := def.ID + "/" + def.Version
		if seenIdentity[identity] {
			return CatalogIndex{}, nil, ErrInvalidTemplate
		}
		seenIdentity[identity] = true

		digest, err := def.ContentDigest()
		if err != nil {
			return CatalogIndex{}, nil, err
		}
		if def.Key != item.Key || def.ID != item.ID || def.Version != item.Version || def.Title != item.Title || digest != item.ContentDigest || !slices.Equal(def.EntryLabels(), item.EntryLabels) {
			return CatalogIndex{}, nil, ErrInvalidIndex
		}
		defs = append(defs, def)
	}
	if len(templateFiles) != 0 {
		return CatalogIndex{}, nil, ErrInvalidIndex
	}
	return idx, defs, nil
}

func validateStrictJSON(data []byte, maxBytes int) error {
	if len(data) == 0 || len(data) > maxBytes {
		return errors.New("JSON exceeds byte limit")
	}
	if !utf8.Valid(data) || bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}) {
		return errors.New("JSON must be UTF-8 without BOM")
	}
	if err := checkJSONEscapes(data); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := walkJSONValue(dec, 0); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON data")
	}
	return nil
}

func checkJSONEscapes(p []byte) error {
	inside := false
	for i := 0; i < len(p); i++ {
		if p[i] == 0 {
			return errors.New("NUL rejected")
		}
		if p[i] == '"' {
			inside = !inside
			continue
		}
		if !inside || p[i] != '\\' {
			continue
		}
		i++
		if i >= len(p) {
			return errors.New("incomplete escape")
		}
		if p[i] != 'u' {
			continue
		}
		if i+4 >= len(p) {
			return errors.New("incomplete unicode escape")
		}
		u, err := strconv.ParseUint(string(p[i+1:i+5]), 16, 16)
		if err != nil || u == 0 || (u >= 0xdc00 && u <= 0xdfff) {
			return errors.New("invalid unicode escape")
		}
		i += 4
		if u >= 0xd800 && u <= 0xdbff {
			if i+6 >= len(p) || p[i+1] != '\\' || p[i+2] != 'u' {
				return errors.New("unpaired high surrogate")
			}
			lo, err := strconv.ParseUint(string(p[i+3:i+7]), 16, 16)
			if err != nil || lo < 0xdc00 || lo > 0xdfff {
				return errors.New("unpaired high surrogate")
			}
			i += 6
		}
	}
	return nil
}

func walkJSONValue(dec *json.Decoder, depth int) error {
	if depth > 64 {
		return errors.New("JSON nesting too deep")
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]struct{}{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := kt.(string)
			if !ok {
				return errors.New("invalid object key")
			}
			if _, dup := seen[key]; dup {
				return errors.New("duplicate JSON key")
			}
			seen[key] = struct{}{}
			if err := walkJSONValue(dec, depth+1); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return errors.New("invalid object end")
		}
	case '[':
		for dec.More() {
			if err := walkJSONValue(dec, depth+1); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return errors.New("invalid array end")
		}
	default:
		return errors.New("unexpected JSON delimiter")
	}
	return nil
}
