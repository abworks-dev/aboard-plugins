package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

const (
	formatSemanticVecV1 = "semantic-vec-v1"
	formatIndexV1       = "index-v1"
	documentContract    = "aboard.knowledge.source/1"
	maxDocumentBytes    = 64 << 20
	maxTextBytes        = 32 << 20
	maxUnits            = 20000
	maxCueOccurrence    = 1000000
	maxLocationOrdinal  = 1000000
	maxPageLabelBytes   = 128
	maxTimestampMS      = 1<<53 - 1
)

var (
	errIndexBinding  = errors.New("invalid Knowledge semantic index binding")
	errIndexDocument = errors.New("invalid Knowledge semantic index document")
	errIndexBudget   = errors.New("Knowledge semantic index budget exceeded")
)

func handle(ctx context.Context, frame knowledge.PluginRequest) (knowledge.PluginResult, error) {
	if frame.Operation != "index" || frame.Index == nil || frame.Source != nil || frame.Retrieval != nil {
		return knowledge.PluginResult{}, knowledge.ErrPluginProtocol
	}
	result := knowledge.PluginResult{
		Version: frame.Version, Operation: frame.Operation, Generation: frame.Generation,
		PackageDigest: frame.PackageDigest, ConfigurationDigest: frame.ConfigurationDigest, Status: "ok",
	}
	index, err := buildIndex(ctx, frame)
	if err != nil {
		result.Status, result.Error = "error", err.Error()
		return result, nil
	}
	result.Index = &index
	if _, err := knowledge.EncodePluginFrame(result); err != nil {
		result.Index = nil
		result.Status, result.Error = "error", "Knowledge semantic index result exceeds the frame budget"
	}
	return result, nil
}

type sourceKey struct {
	id      string
	version int64
}

func buildIndex(ctx context.Context, frame knowledge.PluginRequest) (knowledge.PluginIndexBuildResult, error) {
	in := frame.Index
	generation := in.Generation
	budget := generation.Budget
	// Outer frame.Generation is the platform binding generation and is validated
	// independently from the inner Knowledge index generation UUID (generation.ID).
	if frame.Version != knowledge.PluginProtocolVersion || !validID(frame.Generation, 128) ||
		!validID(generation.ID, 128) || !validDigest(generation.PackageDigest) || !validDigest(generation.ConfigDigest) ||
		frame.PackageDigest != generation.PackageDigest || frame.ConfigurationDigest != generation.ConfigDigest ||
		!supportedFormat(generation.Format) || generation.State != "building" ||
		len(generation.Sources) == 0 || len(generation.Sources) != len(in.Documents) ||
		budget.MaxBytes < 0 || budget.MaxResults < 0 || budget.Timeout < 0 {
		return knowledge.PluginIndexBuildResult{}, errIndexBinding
	}
	if budget.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(budget.Timeout))
		defer cancel()
	}

	sources := make(map[sourceKey]string, len(generation.Sources))
	for _, source := range generation.Sources {
		key := sourceKey{source.SourceID, source.Version}
		if !validID(source.SourceID, 128) || source.Version < 1 || !validDigest(source.ContentDigest) || sources[key] != "" {
			return knowledge.PluginIndexBuildResult{}, errIndexBinding
		}
		sources[key] = source.ContentDigest
	}

	limitBytes, limitUnits := int64(maxTextBytes), maxUnits
	if budget.MaxBytes > 0 {
		limitBytes = min(limitBytes, budget.MaxBytes)
	}
	if budget.MaxResults > 0 {
		limitUnits = min(limitUnits, budget.MaxResults)
	}
	var entries []knowledge.PluginIndexEntry
	var textBytes int64
	for _, item := range in.Documents {
		if err := ctx.Err(); err != nil {
			return knowledge.PluginIndexBuildResult{}, err
		}
		key := sourceKey{item.Source.SourceID, item.Source.Version}
		if expected := sources[key]; expected == "" || expected != item.Source.ContentDigest {
			return knowledge.PluginIndexBuildResult{}, errIndexBinding
		}
		delete(sources, key)

		doc := item.Document
		if !validDocument(doc) {
			return knowledge.PluginIndexBuildResult{}, errIndexDocument
		}
		if len(doc.Units) > limitUnits-len(entries) {
			return knowledge.PluginIndexBuildResult{}, errIndexBudget
		}
		seenUnits := make(map[string]bool, len(doc.Units))
		seenCues := make(map[int]bool)
		for _, unit := range doc.Units {
			if !validID(unit.ID, 256) || seenUnits[unit.ID] || !utf8.ValidString(unit.Text) ||
				strings.TrimSpace(unit.Text) == "" || strings.ContainsRune(unit.Text, 0) ||
				!validLocation(doc.Kind, unit.Location) {
				return knowledge.PluginIndexBuildResult{}, errIndexDocument
			}
			seenUnits[unit.ID] = true
			if cue := unit.Location.CueOccurrence; cue != 0 {
				if seenCues[cue] {
					return knowledge.PluginIndexBuildResult{}, errIndexDocument
				}
				seenCues[cue] = true
			}
			textBytes += int64(len(unit.Text))
			if textBytes > limitBytes {
				return knowledge.PluginIndexBuildResult{}, errIndexBudget
			}
			lexical, err := extractLexicalTerms(ctx, unit.Text)
			if err != nil {
				return knowledge.PluginIndexBuildResult{}, err
			}
			var terms []string
			if generation.Format == formatSemanticVecV1 {
				vec, err := embedUnit(ctx, unit.Text)
				if err != nil {
					return knowledge.PluginIndexBuildResult{}, err
				}
				terms = make([]string, 0, 1+len(lexical))
				terms = append(terms, encodeVectorTerm(vec))
				terms = append(terms, lexical...)
			} else {
				// index-v1 keeps strictly verbatim source substrings in Terms so
				// Host partial-view substring filters remain satisfied.
				terms = lexical
			}
			entries = append(entries, knowledge.PluginIndexEntry{
				SourceID: item.Source.SourceID, Version: item.Source.Version, UnitID: unit.ID,
				Start: 0, End: len(unit.Text), Text: unit.Text, Terms: terms,
			})
		}
	}
	slices.SortFunc(entries, func(a, b knowledge.PluginIndexEntry) int {
		return cmp.Or(cmp.Compare(a.SourceID, b.SourceID), cmp.Compare(a.Version, b.Version), cmp.Compare(a.UnitID, b.UnitID))
	})
	artifact := knowledge.PluginIndexArtifact{
		GenerationID: generation.ID, PackageDigest: generation.PackageDigest, ConfigDigest: generation.ConfigDigest,
		Format: generation.Format, Entries: entries,
	}
	raw, err := json.Marshal(artifact)
	if err != nil {
		return knowledge.PluginIndexBuildResult{}, err
	}
	sum := sha256.Sum256(raw)
	artifact.Digest = hex.EncodeToString(sum[:])
	if err := ctx.Err(); err != nil {
		return knowledge.PluginIndexBuildResult{}, err
	}
	return knowledge.PluginIndexBuildResult{
		GenerationID: generation.ID, Sources: generation.Sources, PackageDigest: generation.PackageDigest,
		ConfigDigest: generation.ConfigDigest, Format: generation.Format, IndexDigest: artifact.Digest, State: "ready",
		Summary: fmt.Sprintf("indexed %d sources and %d units (%s, dim=%d)", len(generation.Sources), len(entries), generation.Format, embeddingDim),
		Artifact: artifact,
	}, nil
}

func supportedFormat(value string) bool {
	return value == formatSemanticVecV1 || value == formatIndexV1
}

func validDocument(doc knowledge.PluginDocument) bool {
	switch doc.Kind {
	case "existing", "srt", "vtt", "txt", "xlsx", "pdf-text":
	default:
		return false
	}
	return doc.Contract == documentContract &&
		validDigest(doc.InputSHA256) && 0 < doc.InputBytes && doc.InputBytes <= maxDocumentBytes &&
		validID(doc.Adapter, 256) && len(doc.Units) > 0
}

func validLocation(kind string, location knowledge.PluginLocation) bool {
	switch kind {
	case "existing":
		return location == (knowledge.PluginLocation{Kind: "existing-text"})
	case "srt", "vtt":
		return location.Kind == "subtitle-cue" && location.PageOrdinal == 0 && location.PageLabel == "" &&
			location.Sheet == "" && location.Range == "" && location.Row == 0 &&
			location.CueOccurrence > 0 && location.CueOccurrence <= maxCueOccurrence &&
			(location.CueID == "" || validID(location.CueID, 256)) &&
			location.StartMS >= 0 && location.EndMS > location.StartMS && location.EndMS <= maxTimestampMS
	case "txt":
		return location.Kind == "text-lines" && location.PageOrdinal == 0 && location.PageLabel == "" &&
			location.Sheet == "" && validID(location.Range, 64) &&
			location.Row >= 1 && location.Row <= maxLocationOrdinal &&
			location.CueOccurrence == 0 && location.CueID == "" && location.StartMS == 0 && location.EndMS == 0
	case "xlsx":
		return location.Kind == "xlsx-row" && location.PageOrdinal == 0 && location.PageLabel == "" &&
			validID(location.Sheet, 128) && validID(location.Range, 64) &&
			location.Row >= 1 && location.Row <= maxLocationOrdinal &&
			location.CueOccurrence == 0 && location.CueID == "" && location.StartMS == 0 && location.EndMS == 0
	case "pdf-text":
		return location.Kind == "pdf-page" && location.PageOrdinal >= 1 && location.PageOrdinal <= maxLocationOrdinal &&
			validPageLabel(location.PageLabel) &&
			location.Sheet == "" && location.Range == "" && location.Row == 0 &&
			location.CueOccurrence == 0 && location.CueID == "" && location.StartMS == 0 && location.EndMS == 0
	default:
		return false
	}
}

func validPageLabel(value string) bool {
	if value == "" {
		return true
	}
	return len(value) <= maxPageLabelBytes && utf8.ValidString(value) &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func validID(value string, limit int) bool {
	return value != "" && len(value) <= limit*utf8.UTFMax && utf8.ValidString(value) &&
		utf8.RuneCountInString(value) <= limit && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func extractLexicalTerms(ctx context.Context, text string) ([]string, error) {
	seen := make(map[string]bool)
	var terms []string
	add := func(term string) {
		if term == "" || seen[term] {
			return
		}
		seen[term] = true
		terms = append(terms, term)
	}
	start := -1
	flush := func(end int) {
		if start >= 0 {
			add(strings.ToLower(text[start:end]))
			start = -1
		}
	}
	for offset, r := range text {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch {
		case unicode.Is(unicode.Han, r):
			flush(offset)
			add(string(r))
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			if start < 0 {
				start = offset
			}
		default:
			flush(offset)
		}
	}
	flush(len(text))
	slices.Sort(terms)
	return terms, nil
}

func validDigest(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
