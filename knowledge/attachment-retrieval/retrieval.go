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
	formatTermsV1 = "terms-v1"
	formatIndexV1 = "index-v1"
	maxQueryBytes = 8192
	maxLimit      = 50
	maxTextBytes  = 32 << 20
)

var (
	errRetrievalBinding = errors.New("invalid Knowledge retrieval binding")
	errRetrievalRequest = errors.New("invalid Knowledge retrieval request")
	errRetrievalStale   = errors.New("stale or inconsistent Knowledge index artifact")
	errRetrievalBudget  = errors.New("Knowledge retrieval budget exceeded")
)

func handle(ctx context.Context, frame knowledge.PluginRequest) (knowledge.PluginResult, error) {
	if frame.Operation != "retrieval" || frame.Retrieval == nil || frame.Source != nil || frame.Index != nil {
		return knowledge.PluginResult{}, knowledge.ErrPluginProtocol
	}
	result := knowledge.PluginResult{
		Version: frame.Version, Operation: frame.Operation, Generation: frame.Generation,
		PackageDigest: frame.PackageDigest, ConfigurationDigest: frame.ConfigurationDigest,
		Status: "ok",
	}
	retrieved, err := retrieve(ctx, frame)
	if err != nil {
		result.Status, result.Error = "error", err.Error()
		return result, nil
	}
	result.Retrieval = &retrieved
	if _, err := knowledge.EncodePluginFrame(result); err != nil {
		result.Retrieval = nil
		result.Status, result.Error = "error", "Knowledge retrieval result exceeds the frame budget"
	}
	return result, nil
}

type sourceKey struct {
	id      string
	version int64
}

func supportedFormat(format string) bool {
	return format == formatTermsV1 || format == formatIndexV1
}

func retrieve(ctx context.Context, frame knowledge.PluginRequest) (knowledge.PluginRetrievalResult, error) {
	if ctx == nil {
		return knowledge.PluginRetrievalResult{}, errRetrievalRequest
	}
	in := frame.Retrieval
	if frame.Version != knowledge.PluginProtocolVersion || !validID(frame.Generation, 128) ||
		!validDigest(frame.PackageDigest) || !validDigest(frame.ConfigurationDigest) {
		return knowledge.PluginRetrievalResult{}, errRetrievalBinding
	}
	trimmedQuery := strings.TrimSpace(in.Query)
	if !validID(in.WorkspaceID, 128) || !validID(in.PrincipalID, 128) ||
		in.Limit < 1 || in.Limit > maxLimit ||
		!validDigest(in.PackageDigest) || !validDigest(in.ConfigDigest) ||
		in.Budget.MaxBytes < 0 || in.Budget.MaxResults < 0 || in.Budget.Timeout < 0 ||
		len(in.Allowed) == 0 || !utf8.ValidString(in.Query) || strings.ContainsRune(in.Query, 0) ||
		trimmedQuery == "" || len(in.Query) > maxQueryBytes {
		return knowledge.PluginRetrievalResult{}, errRetrievalRequest
	}
	if in.Budget.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(in.Budget.Timeout))
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return knowledge.PluginRetrievalResult{}, err
	}

	gen := in.Generation
	// Outer frame.Generation is the platform binding generation (validated above),
	// which is independent of the inner Knowledge index generation UUID (gen.ID).
	if !validID(gen.ID, 128) || gen.State != "published" ||
		!supportedFormat(gen.Format) || !validDigest(gen.PackageDigest) || !validDigest(gen.ConfigDigest) ||
		gen.Budget.MaxBytes < 0 || gen.Budget.MaxResults < 0 || gen.Budget.Timeout < 0 ||
		len(gen.Sources) == 0 {
		return knowledge.PluginRetrievalResult{}, errRetrievalBinding
	}
	// The inner PackageDigest/ConfigDigest bind the Index generation and artifact,
	// independently of the outer Retrieval plugin's own frame binding.
	if gen.PackageDigest != in.PackageDigest || gen.ConfigDigest != in.ConfigDigest {
		return knowledge.PluginRetrievalResult{}, errRetrievalBinding
	}

	genSources := make(map[sourceKey]string, len(gen.Sources))
	for _, source := range gen.Sources {
		key := sourceKey{source.SourceID, source.Version}
		if !validID(source.SourceID, 128) || source.Version < 1 || !validDigest(source.ContentDigest) || genSources[key] != "" {
			return knowledge.PluginRetrievalResult{}, errRetrievalBinding
		}
		genSources[key] = source.ContentDigest
	}

	allowed := make(map[sourceKey]string, len(in.Allowed))
	for _, item := range in.Allowed {
		key := sourceKey{item.SourceID, item.Version}
		if !validID(item.SourceID, 128) || item.Version < 1 || !validDigest(item.ContentDigest) || allowed[key] != "" {
			return knowledge.PluginRetrievalResult{}, errRetrievalRequest
		}
		allowed[key] = item.ContentDigest
	}

	if err := validateArtifact(in.Index, in); err != nil {
		return knowledge.PluginRetrievalResult{}, err
	}

	terms, err := tokenizeTerms(ctx, in.Query)
	if err != nil {
		return knowledge.PluginRetrievalResult{}, err
	}
	if len(terms) == 0 {
		return knowledge.PluginRetrievalResult{}, errRetrievalRequest
	}
	wanted := make(map[string]bool, len(terms))
	for _, term := range terms {
		wanted[term] = true
	}

	limitBytes := int64(maxTextBytes)
	if in.Budget.MaxBytes > 0 {
		limitBytes = min(limitBytes, in.Budget.MaxBytes)
	}
	var scannedBytes int64
	candidates := make([]knowledge.PluginRetrievalCandidate, 0)
	for _, entry := range in.Index.Entries {
		if err := ctx.Err(); err != nil {
			return knowledge.PluginRetrievalResult{}, err
		}
		key := sourceKey{entry.SourceID, entry.Version}
		allowedDigest, ok := allowed[key]
		if !ok {
			continue
		}
		genDigest, inGen := genSources[key]
		if !inGen || genDigest != allowedDigest || !validID(entry.UnitID, 256) ||
			!utf8.ValidString(entry.Text) || strings.ContainsRune(entry.Text, 0) ||
			entry.Start < 0 || entry.End <= entry.Start || entry.End > len(entry.Text) {
			return knowledge.PluginRetrievalResult{}, errRetrievalStale
		}
		scannedBytes += int64(len(entry.Text))
		if scannedBytes > limitBytes {
			return knowledge.PluginRetrievalResult{}, errRetrievalBudget
		}
		matched := 0
		seen := make(map[string]bool, len(wanted))
		for _, term := range entry.Terms {
			if wanted[term] && !seen[term] {
				matched++
				seen[term] = true
			}
		}
		if matched == 0 {
			continue
		}
		start, end := matchSpan(entry.Text, trimmedQuery, wanted)
		if start < entry.Start || end <= start || end > entry.End {
			continue
		}
		candidates = append(candidates, knowledge.PluginRetrievalCandidate{
			GenerationID:  gen.ID,
			PackageDigest: in.PackageDigest,
			ConfigDigest:  in.ConfigDigest,
			SourceID:      entry.SourceID,
			Version:       entry.Version,
			UnitID:        entry.UnitID,
			Start:         start,
			End:           end,
			Text:          entry.Text[start:end],
			Score:         float64(matched) / float64(len(wanted)),
			Summary:       fmt.Sprintf("source=%s version=%d unit=%s", entry.SourceID, entry.Version, entry.UnitID),
		})
	}

	slices.SortStableFunc(candidates, func(a, b knowledge.PluginRetrievalCandidate) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.SourceID, b.SourceID), cmp.Compare(a.Version, b.Version), cmp.Compare(a.UnitID, b.UnitID))
	})
	limit := in.Limit
	if in.Budget.MaxResults > 0 && in.Budget.MaxResults < limit {
		limit = in.Budget.MaxResults
	}
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	if err := ctx.Err(); err != nil {
		return knowledge.PluginRetrievalResult{}, err
	}
	return knowledge.PluginRetrievalResult{
		GenerationID: gen.ID,
		Candidates:   candidates,
		Summary:      fmt.Sprintf("retrieved generation=%s candidates=%d allowed=%d", gen.ID, len(candidates), len(in.Allowed)),
	}, nil
}

func validateArtifact(artifact knowledge.PluginIndexArtifact, in *knowledge.PluginRetrievalRequest) error {
	if artifact.GenerationID != in.Generation.ID || artifact.PackageDigest != in.PackageDigest ||
		artifact.ConfigDigest != in.ConfigDigest || artifact.Format != in.Generation.Format ||
		!validDigest(artifact.Digest) {
		return errRetrievalStale
	}
	canonical := artifact
	canonical.Digest = ""
	raw, err := json.Marshal(canonical)
	if err != nil {
		return errRetrievalStale
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != artifact.Digest {
		return errRetrievalStale
	}
	return nil
}

func tokenizeTerms(ctx context.Context, text string) ([]string, error) {
	var terms []string
	start := -1
	flush := func(end int) {
		if start >= 0 {
			terms = append(terms, strings.ToLower(text[start:end]))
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
			terms = append(terms, string(r))
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			if start < 0 {
				start = offset
			}
		default:
			flush(offset)
		}
	}
	flush(len(text))
	return terms, nil
}

func matchSpan(text, query string, wanted map[string]bool) (int, int) {
	if query != "" {
		if start, end := matchPhraseSpan(text, query); start >= 0 && end > start {
			return start, end
		}
	}
	start := -1
	for offset, r := range text {
		switch {
		case unicode.Is(unicode.Han, r):
			if start >= 0 {
				if wanted[strings.ToLower(text[start:offset])] {
					return start, offset
				}
				start = -1
			}
			if wanted[string(r)] {
				end := offset + utf8.RuneLen(r)
				for end < len(text) {
					nextRune, size := utf8.DecodeRuneInString(text[end:])
					if !unicode.Is(unicode.Han, nextRune) || !wanted[string(nextRune)] {
						break
					}
					end += size
				}
				return offset, end
			}
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			if start < 0 {
				start = offset
			}
		default:
			if start >= 0 {
				if wanted[strings.ToLower(text[start:offset])] {
					return start, offset
				}
				start = -1
			}
		}
	}
	if start >= 0 && wanted[strings.ToLower(text[start:])] {
		return start, len(text)
	}
	return -1, -1
}

// matchPhraseSpan finds the first case-insensitive rune-exact match of query in
// text and returns exact UTF-8 byte offsets within text.
func matchPhraseSpan(text, query string) (int, int) {
	if idx := strings.Index(text, query); idx >= 0 {
		return idx, idx + len(query)
	}
	qRunes := []rune(query)
	if len(qRunes) == 0 {
		return -1, -1
	}
	for i := range qRunes {
		qRunes[i] = unicode.ToLower(qRunes[i])
	}
	for offset := range text {
		pos := offset
		matched := true
		for _, qr := range qRunes {
			if pos >= len(text) {
				matched = false
				break
			}
			tr, size := utf8.DecodeRuneInString(text[pos:])
			if unicode.ToLower(tr) != qr {
				matched = false
				break
			}
			pos += size
		}
		if matched {
			return offset, pos
		}
	}
	return -1, -1
}

func validID(value string, limit int) bool {
	return value != "" && len(value) <= limit*utf8.UTFMax && utf8.ValidString(value) &&
		utf8.RuneCountInString(value) <= limit && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, unicode.IsControl) < 0 && !strings.ContainsAny(value, "\\/")
}

func validDigest(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
