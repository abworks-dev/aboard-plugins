package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

const (
	embeddingFormatV1 = "embedding-vec-v1"
	maxUnitsPerCall   = 50000
	maxBatchTextsCap  = 256
	maxBatchBytesCap  = 4 << 20
	maxDimensionsCap  = 4096
	maxResultsCap     = 50
	maxQueryBytes     = 8192
	hybridCosWeight   = 0.75
	hybridLexWeight   = 0.25
)

var (
	errGatewayBinding      = errors.New("invalid Knowledge embedding gateway binding")
	errGatewayRequest      = errors.New("invalid Knowledge embedding gateway request")
	errBatchBudgetExceeded = errors.New("unit exceeds maxBatchBytes budget")
	errVectorCountMismatch = errors.New("embedding vector count or identity mismatch")
	errInvalidVector       = errors.New("invalid, non-finite, or wrong-dimension embedding vector")
	errZeroVector          = errors.New("all-zero embedding vector is forbidden")
	errModelDrift          = errors.New("embedding modelId, dimensions, or fingerprint mismatch")
	errTamperedIndex       = errors.New("tampered or invalid embedding index artifact")
)

// --- Operation 1: prepare-batches ---

type DocumentUnitInput struct {
	SourceID      string `json:"sourceId"`
	Version       int64  `json:"version"`
	ContentDigest string `json:"contentDigest"`
	UnitID        string `json:"unitId"`
	Text          string `json:"text"`
	ByteStart     int    `json:"byteStart"`
	ByteEnd       int    `json:"byteEnd"`
}

type PrepareBatchesRequest struct {
	WorkspaceID   string              `json:"workspaceId"`
	PrincipalID   string              `json:"principalId"`
	ModelID       string              `json:"modelId"`
	MaxBatchTexts int                 `json:"maxBatchTexts"`
	MaxBatchBytes int                 `json:"maxBatchBytes"`
	Units         []DocumentUnitInput `json:"units"`
}

type PreparedEmbeddingItem struct {
	SourceID       string `json:"sourceId"`
	Version        int64  `json:"version"`
	ContentDigest  string `json:"contentDigest"`
	UnitID         string `json:"unitId"`
	ByteStart      int    `json:"byteStart"`
	ByteEnd        int    `json:"byteEnd"`
	NormalizedText string `json:"normalizedText"`
	InputSha256    string `json:"inputSha256"`
}

type EmbeddingBatch struct {
	BatchIndex int                     `json:"batchIndex"`
	TotalBytes int                     `json:"totalBytes"`
	Items      []PreparedEmbeddingItem `json:"items"`
}

type PrepareBatchesResult struct {
	ModelID        string           `json:"modelId"`
	TotalUnits     int              `json:"totalUnits"`
	BatchCount     int              `json:"batchCount"`
	BatchSetDigest string           `json:"batchSetDigest"`
	Batches        []EmbeddingBatch `json:"batches"`
}

// --- Operation 2: pack-embeddings ---

type PackedUnitInput struct {
	SourceID      string `json:"sourceId"`
	Version       int64  `json:"version"`
	ContentDigest string `json:"contentDigest"`
	UnitID        string `json:"unitId"`
	Text          string `json:"text"`
	ByteStart     int    `json:"byteStart"`
	ByteEnd       int    `json:"byteEnd"`
	InputSha256   string `json:"inputSha256"`
}

type HostEmbeddingVector struct {
	UnitID      string    `json:"unitId"`
	InputSha256 string    `json:"inputSha256"`
	Values      []float64 `json:"values"`
}

type PackEmbeddingsRequest struct {
	GenerationID  string                `json:"generationId"`
	PackageDigest string                `json:"packageDigest"`
	ConfigDigest  string                `json:"configDigest"`
	ModelID       string                `json:"modelId"`
	Dimensions    int                   `json:"dimensions"`
	Units         []PackedUnitInput     `json:"units"`
	Vectors       []HostEmbeddingVector `json:"vectors"`
}

type EmbeddingIndexEntry struct {
	SourceID      string    `json:"sourceId"`
	Version       int64     `json:"version"`
	ContentDigest string    `json:"contentDigest"`
	UnitID        string    `json:"unitId"`
	ByteStart     int       `json:"byteStart"`
	ByteEnd       int       `json:"byteEnd"`
	Text          string    `json:"text"`
	InputSha256   string    `json:"inputSha256"`
	Terms         []string  `json:"terms"`
	Vector        []float32 `json:"vector"`
}

type EmbeddingIndexArtifact struct {
	Format           string                `json:"format"`
	GenerationID     string                `json:"generationId"`
	PackageDigest    string                `json:"packageDigest"`
	ConfigDigest     string                `json:"configDigest"`
	ModelID          string                `json:"modelId"`
	Dimensions       int                   `json:"dimensions"`
	ModelFingerprint string                `json:"modelFingerprint"`
	IndexSha256      string                `json:"indexSha256"`
	Entries          []EmbeddingIndexEntry `json:"entries"`
}

type PackEmbeddingsResult struct {
	GenerationID     string                 `json:"generationId"`
	ModelID          string                 `json:"modelId"`
	Dimensions       int                    `json:"dimensions"`
	ModelFingerprint string                 `json:"modelFingerprint"`
	IndexSha256      string                 `json:"indexSha256"`
	EntryCount       int                    `json:"entryCount"`
	EmbeddingIndex   EmbeddingIndexArtifact `json:"embeddingIndex"`
}

// --- Operation 3: score-query ---

type AllowedSourceVersion struct {
	SourceID      string `json:"sourceId"`
	Version       int64  `json:"version"`
	ContentDigest string `json:"contentDigest"`
}

type ScoreQueryRequest struct {
	WorkspaceID           string                 `json:"workspaceId"`
	PrincipalID           string                 `json:"principalId"`
	ModelID               string                 `json:"modelId"`
	Dimensions            int                    `json:"dimensions"`
	QueryVector           []float64              `json:"queryVector"`
	LexicalQuery          string                 `json:"lexicalQuery,omitempty"`
	MinCosine             float64                `json:"minCosine,omitempty"`
	MaxResults            int                    `json:"maxResults"`
	AllowedSourceVersions []AllowedSourceVersion `json:"allowedSourceVersions"`
	EmbeddingIndex        EmbeddingIndexArtifact `json:"embeddingIndex"`
}

type ScoredCitation struct {
	SourceID    string  `json:"sourceId"`
	Version     int64   `json:"version"`
	UnitID      string  `json:"unitId"`
	ByteStart   int     `json:"byteStart"`
	ByteEnd     int     `json:"byteEnd"`
	CosineScore float64 `json:"cosineScore"`
	HybridScore float64 `json:"hybridScore"`
	Snippet     string  `json:"snippet"`
}

type ScoreQueryResult struct {
	GenerationID     string           `json:"generationId"`
	ModelID          string           `json:"modelId"`
	Dimensions       int              `json:"dimensions"`
	ModelFingerprint string           `json:"modelFingerprint"`
	CandidateCount   int              `json:"candidateCount"`
	Citations        []ScoredCitation `json:"citations"`
}

func handleGateway(ctx context.Context, frame GatewayRequest) (GatewayResult, error) {
	if frame.Version != knowledge.PluginProtocolVersion || !validID(frame.Generation, 128) ||
		!validDigest(frame.PackageDigest) || !validDigest(frame.ConfigurationDigest) {
		return GatewayResult{}, knowledge.ErrPluginProtocol
	}
	res := GatewayResult{
		Version:             frame.Version,
		Operation:           frame.Operation,
		Generation:          frame.Generation,
		PackageDigest:       frame.PackageDigest,
		ConfigurationDigest: frame.ConfigurationDigest,
		Status:              "ok",
	}

	switch frame.Operation {
	case "prepare-batches":
		if frame.PrepareBatches == nil || frame.PackEmbeddings != nil || frame.ScoreQuery != nil {
			return GatewayResult{}, knowledge.ErrPluginProtocol
		}
		out, err := runPrepareBatches(ctx, frame.PrepareBatches)
		if err != nil {
			res.Status, res.Error = "error", err.Error()
			return res, nil
		}
		res.PrepareBatches = &out
	case "pack-embeddings":
		if frame.PackEmbeddings == nil || frame.PrepareBatches != nil || frame.ScoreQuery != nil {
			return GatewayResult{}, knowledge.ErrPluginProtocol
		}
		out, err := runPackEmbeddings(ctx, frame, frame.PackEmbeddings)
		if err != nil {
			res.Status, res.Error = "error", err.Error()
			return res, nil
		}
		res.PackEmbeddings = &out
	case "score-query":
		if frame.ScoreQuery == nil || frame.PrepareBatches != nil || frame.PackEmbeddings != nil {
			return GatewayResult{}, knowledge.ErrPluginProtocol
		}
		out, err := runScoreQuery(ctx, frame.ScoreQuery)
		if err != nil {
			res.Status, res.Error = "error", err.Error()
			return res, nil
		}
		res.ScoreQuery = &out
	default:
		return GatewayResult{}, knowledge.ErrPluginProtocol
	}

	if _, err := encodeGatewayFrame(res); err != nil {
		res.PrepareBatches = nil
		res.PackEmbeddings = nil
		res.ScoreQuery = nil
		res.Status, res.Error = "error", "Knowledge embedding gateway result exceeds the 32 MiB frame budget"
	}
	return res, nil
}

type unitKey struct {
	sourceID string
	version  int64
	unitID   string
}

type sourceKey struct {
	sourceID string
	version  int64
}

func runPrepareBatches(ctx context.Context, in *PrepareBatchesRequest) (PrepareBatchesResult, error) {
	if err := ctx.Err(); err != nil {
		return PrepareBatchesResult{}, err
	}
	if !validID(in.WorkspaceID, 128) || !validID(in.PrincipalID, 128) || !validModelID(in.ModelID) ||
		in.MaxBatchTexts < 1 || in.MaxBatchTexts > maxBatchTextsCap ||
		in.MaxBatchBytes < 1 || in.MaxBatchBytes > maxBatchBytesCap ||
		len(in.Units) == 0 || len(in.Units) > maxUnitsPerCall {
		return PrepareBatchesResult{}, errGatewayRequest
	}

	seen := make(map[unitKey]bool, len(in.Units))
	items := make([]PreparedEmbeddingItem, 0, len(in.Units))
	for _, u := range in.Units {
		if err := ctx.Err(); err != nil {
			return PrepareBatchesResult{}, err
		}
		if !validID(u.SourceID, 128) || u.Version < 1 || !validDigest(u.ContentDigest) || !validID(u.UnitID, 256) ||
			!utf8.ValidString(u.Text) || strings.ContainsRune(u.Text, 0) ||
			u.ByteStart < 0 || u.ByteEnd <= u.ByteStart || u.ByteEnd-u.ByteStart != len(u.Text) {
			return PrepareBatchesResult{}, errGatewayRequest
		}
		key := unitKey{u.SourceID, u.Version, u.UnitID}
		if seen[key] {
			return PrepareBatchesResult{}, errGatewayRequest
		}
		seen[key] = true

		normalized := normalizeEmbeddingText(u.Text)
		if normalized == "" {
			return PrepareBatchesResult{}, errGatewayRequest
		}
		if len(normalized) > in.MaxBatchBytes {
			return PrepareBatchesResult{}, errBatchBudgetExceeded
		}
		items = append(items, PreparedEmbeddingItem{
			SourceID:       u.SourceID,
			Version:        u.Version,
			ContentDigest:  u.ContentDigest,
			UnitID:         u.UnitID,
			ByteStart:      u.ByteStart,
			ByteEnd:        u.ByteEnd,
			NormalizedText: normalized,
			InputSha256:    sha256Hex([]byte(normalized)),
		})
	}

	slices.SortFunc(items, func(a, b PreparedEmbeddingItem) int {
		return cmp.Or(cmp.Compare(a.SourceID, b.SourceID), cmp.Compare(a.Version, b.Version), cmp.Compare(a.UnitID, b.UnitID))
	})

	var batches []EmbeddingBatch
	var cur []PreparedEmbeddingItem
	curBytes := 0
	flush := func() {
		if len(cur) == 0 {
			return
		}
		batches = append(batches, EmbeddingBatch{
			BatchIndex: len(batches),
			TotalBytes: curBytes,
			Items:      cur,
		})
		cur = nil
		curBytes = 0
	}
	for _, item := range items {
		itemBytes := len(item.NormalizedText)
		if len(cur) > 0 && (len(cur) >= in.MaxBatchTexts || curBytes+itemBytes > in.MaxBatchBytes) {
			flush()
		}
		cur = append(cur, item)
		curBytes += itemBytes
	}
	flush()

	rawBatches, err := json.Marshal(batches)
	if err != nil {
		return PrepareBatchesResult{}, err
	}
	return PrepareBatchesResult{
		ModelID:        in.ModelID,
		TotalUnits:     len(items),
		BatchCount:     len(batches),
		BatchSetDigest: sha256Hex(rawBatches),
		Batches:        batches,
	}, nil
}

func runPackEmbeddings(ctx context.Context, frame GatewayRequest, in *PackEmbeddingsRequest) (PackEmbeddingsResult, error) {
	if err := ctx.Err(); err != nil {
		return PackEmbeddingsResult{}, err
	}
	if !validID(in.GenerationID, 128) || !validDigest(in.PackageDigest) || !validDigest(in.ConfigDigest) ||
		in.PackageDigest != frame.PackageDigest || in.ConfigDigest != frame.ConfigurationDigest {
		return PackEmbeddingsResult{}, errGatewayBinding
	}
	if !validModelID(in.ModelID) || in.Dimensions < 1 || in.Dimensions > maxDimensionsCap ||
		len(in.Units) == 0 || len(in.Units) > maxUnitsPerCall {
		return PackEmbeddingsResult{}, errGatewayRequest
	}
	if len(in.Vectors) != len(in.Units) {
		return PackEmbeddingsResult{}, errVectorCountMismatch
	}

	seen := make(map[unitKey]bool, len(in.Units))
	entries := make([]EmbeddingIndexEntry, 0, len(in.Units))
	for i, u := range in.Units {
		if err := ctx.Err(); err != nil {
			return PackEmbeddingsResult{}, err
		}
		if !validID(u.SourceID, 128) || u.Version < 1 || !validDigest(u.ContentDigest) || !validID(u.UnitID, 256) ||
			!utf8.ValidString(u.Text) || strings.ContainsRune(u.Text, 0) ||
			u.ByteStart < 0 || u.ByteEnd <= u.ByteStart || u.ByteEnd-u.ByteStart != len(u.Text) ||
			!validDigest(u.InputSha256) {
			return PackEmbeddingsResult{}, errGatewayRequest
		}
		key := unitKey{u.SourceID, u.Version, u.UnitID}
		if seen[key] {
			return PackEmbeddingsResult{}, errGatewayRequest
		}
		seen[key] = true

		normalized := normalizeEmbeddingText(u.Text)
		if normalized == "" || sha256Hex([]byte(normalized)) != u.InputSha256 {
			return PackEmbeddingsResult{}, errVectorCountMismatch
		}
		vec := in.Vectors[i]
		if vec.UnitID != u.UnitID || vec.InputSha256 != u.InputSha256 {
			return PackEmbeddingsResult{}, errVectorCountMismatch
		}
		normVec, err := normalizeVector(vec.Values, in.Dimensions)
		if err != nil {
			return PackEmbeddingsResult{}, err
		}
		terms, err := extractLexicalTerms(ctx, u.Text)
		if err != nil {
			return PackEmbeddingsResult{}, err
		}
		entries = append(entries, EmbeddingIndexEntry{
			SourceID:      u.SourceID,
			Version:       u.Version,
			ContentDigest: u.ContentDigest,
			UnitID:        u.UnitID,
			ByteStart:     u.ByteStart,
			ByteEnd:       u.ByteEnd,
			Text:          u.Text,
			InputSha256:   u.InputSha256,
			Terms:         terms,
			Vector:        normVec,
		})
	}

	slices.SortFunc(entries, func(a, b EmbeddingIndexEntry) int {
		return cmp.Or(cmp.Compare(a.SourceID, b.SourceID), cmp.Compare(a.Version, b.Version), cmp.Compare(a.UnitID, b.UnitID))
	})

	fingerprint := computeModelFingerprint(in.ModelID, in.Dimensions)
	artifact := EmbeddingIndexArtifact{
		Format:           embeddingFormatV1,
		GenerationID:     in.GenerationID,
		PackageDigest:    in.PackageDigest,
		ConfigDigest:     in.ConfigDigest,
		ModelID:          in.ModelID,
		Dimensions:       in.Dimensions,
		ModelFingerprint: fingerprint,
		Entries:          entries,
	}
	raw, err := json.Marshal(artifact)
	if err != nil {
		return PackEmbeddingsResult{}, err
	}
	artifact.IndexSha256 = sha256Hex(raw)
	return PackEmbeddingsResult{
		GenerationID:     artifact.GenerationID,
		ModelID:          artifact.ModelID,
		Dimensions:       artifact.Dimensions,
		ModelFingerprint: artifact.ModelFingerprint,
		IndexSha256:      artifact.IndexSha256,
		EntryCount:       len(artifact.Entries),
		EmbeddingIndex:   artifact,
	}, nil
}

func runScoreQuery(ctx context.Context, in *ScoreQueryRequest) (ScoreQueryResult, error) {
	if err := ctx.Err(); err != nil {
		return ScoreQueryResult{}, err
	}
	if !validID(in.WorkspaceID, 128) || !validID(in.PrincipalID, 128) ||
		!validModelID(in.ModelID) || in.Dimensions < 1 || in.Dimensions > maxDimensionsCap ||
		in.MaxResults < 1 || in.MaxResults > maxResultsCap ||
		len(in.AllowedSourceVersions) == 0 ||
		math.IsNaN(in.MinCosine) || math.IsInf(in.MinCosine, 0) || in.MinCosine < 0 || in.MinCosine > 1 ||
		!utf8.ValidString(in.LexicalQuery) || strings.ContainsRune(in.LexicalQuery, 0) || len(in.LexicalQuery) > maxQueryBytes {
		return ScoreQueryResult{}, errGatewayRequest
	}

	idx := in.EmbeddingIndex
	if err := validateEmbeddingIndex(idx); err != nil {
		return ScoreQueryResult{}, err
	}
	expectedFP := computeModelFingerprint(in.ModelID, in.Dimensions)
	if idx.ModelID != in.ModelID || idx.Dimensions != in.Dimensions || idx.ModelFingerprint != expectedFP {
		return ScoreQueryResult{}, errModelDrift
	}

	queryVec, err := normalizeVector(in.QueryVector, in.Dimensions)
	if err != nil {
		return ScoreQueryResult{}, err
	}

	allowed := make(map[sourceKey]string, len(in.AllowedSourceVersions))
	for _, a := range in.AllowedSourceVersions {
		key := sourceKey{a.SourceID, a.Version}
		if !validID(a.SourceID, 128) || a.Version < 1 || !validDigest(a.ContentDigest) || allowed[key] != "" {
			return ScoreQueryResult{}, errGatewayRequest
		}
		allowed[key] = a.ContentDigest
	}

	var wantedTerms map[string]bool
	trimmedLex := strings.TrimSpace(in.LexicalQuery)
	if trimmedLex != "" {
		terms, err := extractLexicalTerms(ctx, trimmedLex)
		if err != nil {
			return ScoreQueryResult{}, err
		}
		if len(terms) > 0 {
			wantedTerms = make(map[string]bool, len(terms))
			for _, t := range terms {
				wantedTerms[t] = true
			}
		}
	}

	citations := make([]ScoredCitation, 0)
	for _, entry := range idx.Entries {
		if err := ctx.Err(); err != nil {
			return ScoreQueryResult{}, err
		}
		allowedDigest, ok := allowed[sourceKey{entry.SourceID, entry.Version}]
		if !ok {
			continue
		}
		if entry.ContentDigest != allowedDigest || !validID(entry.UnitID, 256) ||
			!utf8.ValidString(entry.Text) || strings.ContainsRune(entry.Text, 0) ||
			entry.ByteStart < 0 || entry.ByteEnd <= entry.ByteStart || entry.ByteEnd-entry.ByteStart != len(entry.Text) {
			return ScoreQueryResult{}, errTamperedIndex
		}
		entryVec, err := validateFloat32Vector(entry.Vector, idx.Dimensions)
		if err != nil {
			return ScoreQueryResult{}, errTamperedIndex
		}
		cos := dotCosine(queryVec, entryVec)
		lex := 0.0
		matched := 0
		if len(wantedTerms) > 0 {
			for _, t := range entry.Terms {
				if wantedTerms[t] {
					matched++
				}
			}
			lex = float64(matched) / float64(len(wantedTerms))
		}
		if cos < in.MinCosine && matched == 0 {
			continue
		}
		hybrid := cos
		if len(wantedTerms) > 0 {
			hybrid = hybridCosWeight*cos + hybridLexWeight*lex
		}
		citations = append(citations, ScoredCitation{
			SourceID:    entry.SourceID,
			Version:     entry.Version,
			UnitID:      entry.UnitID,
			ByteStart:   entry.ByteStart,
			ByteEnd:     entry.ByteEnd,
			CosineScore: round4(cos),
			HybridScore: round4(hybrid),
			Snippet:     entry.Text,
		})
	}

	slices.SortStableFunc(citations, func(a, b ScoredCitation) int {
		if a.HybridScore != b.HybridScore {
			if a.HybridScore > b.HybridScore {
				return -1
			}
			return 1
		}
		if a.CosineScore != b.CosineScore {
			if a.CosineScore > b.CosineScore {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.SourceID, b.SourceID), cmp.Compare(a.Version, b.Version), cmp.Compare(a.UnitID, b.UnitID))
	})
	if len(citations) > in.MaxResults {
		citations = citations[:in.MaxResults]
	}

	return ScoreQueryResult{
		GenerationID:     idx.GenerationID,
		ModelID:          idx.ModelID,
		Dimensions:       idx.Dimensions,
		ModelFingerprint: idx.ModelFingerprint,
		CandidateCount:   len(citations),
		Citations:        citations,
	}, nil
}

func validateEmbeddingIndex(idx EmbeddingIndexArtifact) error {
	if idx.Format != embeddingFormatV1 || !validID(idx.GenerationID, 128) ||
		!validDigest(idx.PackageDigest) || !validDigest(idx.ConfigDigest) ||
		!validModelID(idx.ModelID) || idx.Dimensions < 1 || idx.Dimensions > maxDimensionsCap ||
		!validDigest(idx.ModelFingerprint) || !validDigest(idx.IndexSha256) ||
		idx.ModelFingerprint != computeModelFingerprint(idx.ModelID, idx.Dimensions) {
		return errTamperedIndex
	}
	canonical := idx
	canonical.IndexSha256 = ""
	raw, err := json.Marshal(canonical)
	if err != nil || sha256Hex(raw) != idx.IndexSha256 {
		return errTamperedIndex
	}
	return nil
}

func normalizeVector(values []float64, expectedDims int) ([]float32, error) {
	if len(values) != expectedDims {
		return nil, errInvalidVector
	}
	var normSq float64
	f32 := make([]float32, expectedDims)
	for i, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > math.MaxFloat32 {
			return nil, errInvalidVector
		}
		fv := float32(v)
		if math.IsNaN(float64(fv)) || math.IsInf(float64(fv), 0) {
			return nil, errInvalidVector
		}
		f32[i] = fv
		normSq += float64(fv) * float64(fv)
	}
	if normSq == 0 || math.IsNaN(normSq) || math.IsInf(normSq, 0) {
		return nil, errZeroVector
	}
	invNorm := 1.0 / math.Sqrt(normSq)
	for i, fv := range f32 {
		f32[i] = float32(float64(fv) * invNorm)
	}
	return f32, nil
}

func validateFloat32Vector(values []float32, expectedDims int) ([]float32, error) {
	if len(values) != expectedDims {
		return nil, errInvalidVector
	}
	var normSq float64
	for _, fv := range values {
		v := float64(fv)
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, errInvalidVector
		}
		normSq += v * v
	}
	if normSq == 0 || math.IsNaN(normSq) || math.IsInf(normSq, 0) {
		return nil, errZeroVector
	}
	invNorm := 1.0 / math.Sqrt(normSq)
	out := make([]float32, expectedDims)
	for i, fv := range values {
		out[i] = float32(float64(fv) * invNorm)
	}
	return out, nil
}

func dotCosine(a, b []float32) float64 {
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	if dot < 0 {
		return 0
	}
	if dot > 1 {
		return 1
	}
	return dot
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func normalizeEmbeddingText(text string) string {
	s := strings.ReplaceAll(text, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

func computeModelFingerprint(modelID string, dimensions int) string {
	payload := fmt.Sprintf("model=%s\ndim=%d\nformat=%s\n", modelID, dimensions, embeddingFormatV1)
	return sha256Hex([]byte(payload))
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

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func validID(value string, limit int) bool {
	return value != "" && len(value) <= limit*utf8.UTFMax && utf8.ValidString(value) &&
		utf8.RuneCountInString(value) <= limit && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, unicode.IsControl) < 0 && !strings.ContainsAny(value, "\\/")
}

func validModelID(value string) bool {
	return value != "" && len(value) <= 128*utf8.UTFMax && utf8.ValidString(value) &&
		utf8.RuneCountInString(value) <= 128 && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func validDigest(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
