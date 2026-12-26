package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const (
	briefingKeyPrefix = "briefing:"
	maxBriefingFrame  = 4 << 20
)

var briefingIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

type BriefingSection struct {
	Heading    string   `json:"heading"`
	Highlights []string `json:"highlights"`
	Confidence float64  `json:"confidence"`
}

type BriefingCitation struct {
	DocID string  `json:"docId"`
	Title string  `json:"title"`
	Score float64 `json:"score"`
}

type BriefingPayload struct {
	Topic     string             `json:"topic"`
	Summary   string             `json:"summary"`
	Sections  []BriefingSection  `json:"sections"`
	Citations []BriefingCitation `json:"citations"`
}

type SummarizeInput struct {
	Briefing *BriefingPayload `json:"briefing"`
}

type SummarizeOutput struct {
	Topic             string  `json:"topic"`
	SectionCount      int     `json:"sectionCount"`
	CitationCount     int     `json:"citationCount"`
	HighlightCount    int     `json:"highlightCount"`
	AverageConfidence float64 `json:"averageConfidence"`
	CoverageScore     float64 `json:"coverageScore"`
	Digest            string  `json:"digest"`
	Markdown          string  `json:"markdown"`
}

type SaveInput struct {
	BriefingID      string           `json:"briefingId"`
	ExpectedVersion *int64           `json:"expectedVersion,omitempty"`
	Briefing        *BriefingPayload `json:"briefing"`
}

type SaveOutput struct {
	BriefingID        string  `json:"briefingId"`
	Key               string  `json:"key"`
	Version           int64   `json:"version"`
	SizeBytes         int64   `json:"sizeBytes"`
	AverageConfidence float64 `json:"averageConfidence"`
	Digest            string  `json:"digest"`
	UpdatedAt         string  `json:"updatedAt"`
}

type GetInput struct {
	BriefingID string `json:"briefingId"`
}

type GetOutput struct {
	Found             bool    `json:"found"`
	BriefingID        string  `json:"briefingId"`
	Version           int64   `json:"version"`
	UpdatedAt         string  `json:"updatedAt"`
	Topic             string  `json:"topic"`
	Summary           string  `json:"summary"`
	SectionCount      int     `json:"sectionCount"`
	CitationCount     int     `json:"citationCount"`
	AverageConfidence float64 `json:"averageConfidence"`
	Markdown          string  `json:"markdown"`
}

type ListInput struct {
	Prefix string `json:"prefix,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

type ListItem struct {
	BriefingID        string  `json:"briefingId"`
	Key               string  `json:"key"`
	Topic             string  `json:"topic"`
	SectionCount      int     `json:"sectionCount"`
	CitationCount     int     `json:"citationCount"`
	AverageConfidence float64 `json:"averageConfidence"`
	Version           int64   `json:"version"`
	UpdatedAt         string  `json:"updatedAt"`
}

type ListOutput struct {
	Count int        `json:"count"`
	Items []ListItem `json:"items"`
}

type storedBriefingRecord struct {
	BriefingID string          `json:"briefingId"`
	Briefing   BriefingPayload `json:"briefing"`
	Summary    SummarizeOutput `json:"summary"`
}

var handlers = map[string]sdk.Handler{
	"briefing.summarize": handleSummarize,
	"briefing.save":      handleSave,
	"briefing.get":       handleGet,
	"briefing.list":      handleList,
}

func main() {
	if err := sdk.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, handlers, sdk.ServeOptions{
		MaxFrameBytes: maxBriefingFrame,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "research-briefing worker failed")
		os.Exit(1)
	}
}

func round4(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return math.Round(v*10000) / 10000
}

func computeSummary(b BriefingPayload) (SummarizeOutput, error) {
	topic := strings.TrimSpace(b.Topic)
	if topic == "" {
		return SummarizeOutput{}, sdk.NewToolError(sdk.CodeInvalidInput, "briefing.topic must be non-empty")
	}
	summary := strings.TrimSpace(b.Summary)

	var (
		confSum        float64
		highlightCount int
		md             strings.Builder
	)
	md.WriteString("# ")
	md.WriteString(topic)
	md.WriteString("\n\n")
	if summary != "" {
		md.WriteString(summary)
		md.WriteString("\n\n")
	}

	for _, sec := range b.Sections {
		if math.IsNaN(sec.Confidence) || math.IsInf(sec.Confidence, 0) || sec.Confidence < 0 || sec.Confidence > 1 {
			return SummarizeOutput{}, sdk.NewToolError(sdk.CodeInvalidInput, "section confidence must be in [0, 1]")
		}
		confSum += sec.Confidence
		highlightCount += len(sec.Highlights)
		md.WriteString("## ")
		md.WriteString(strings.TrimSpace(sec.Heading))
		md.WriteString(fmt.Sprintf(" (置信度 %.0f%%)\n", sec.Confidence*100))
		for _, h := range sec.Highlights {
			md.WriteString("- ")
			md.WriteString(strings.TrimSpace(h))
			md.WriteString("\n")
		}
		md.WriteString("\n")
	}

	var scoreSum float64
	if len(b.Citations) > 0 {
		md.WriteString("## 引用出处\n")
		for _, c := range b.Citations {
			if math.IsNaN(c.Score) || math.IsInf(c.Score, 0) || c.Score < 0 || c.Score > 1 {
				return SummarizeOutput{}, sdk.NewToolError(sdk.CodeInvalidInput, "citation score must be in [0, 1]")
			}
			scoreSum += c.Score
			md.WriteString(fmt.Sprintf("- [%s] %s (相关度 %.2f)\n", strings.TrimSpace(c.DocID), strings.TrimSpace(c.Title), c.Score))
		}
	}

	avgConf := 0.0
	if len(b.Sections) > 0 {
		avgConf = round4(confSum / float64(len(b.Sections)))
	}
	coverage := 0.0
	if len(b.Citations) > 0 {
		avgCite := scoreSum / float64(len(b.Citations))
		density := math.Min(1.0, float64(len(b.Citations))/float64(max(1, len(b.Sections))))
		coverage = round4(0.6*avgCite + 0.4*density)
	}

	canonical, err := json.Marshal(b)
	if err != nil {
		return SummarizeOutput{}, sdk.NewToolError(sdk.CodeInvalidInput, "failed to encode briefing")
	}
	sum := sha256.Sum256(canonical)

	markdown := strings.TrimSpace(md.String())
	if len([]rune(markdown)) > 32768 {
		markdown = string([]rune(markdown)[:32768])
	}

	return SummarizeOutput{
		Topic:             topic,
		SectionCount:      len(b.Sections),
		CitationCount:     len(b.Citations),
		HighlightCount:    highlightCount,
		AverageConfidence: avgConf,
		CoverageScore:     coverage,
		Digest:            hex.EncodeToString(sum[:]),
		Markdown:          markdown,
	}, nil
}

func handleSummarize(_ context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req SummarizeInput
	if err := sdk.DecodeStrictWithLimit(input, &req, maxBriefingFrame); err != nil || req.Briefing == nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "expected briefing object")
	}
	out, err := computeSummary(*req.Briefing)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func handleSave(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req SaveInput
	if err := sdk.DecodeStrictWithLimit(input, &req, maxBriefingFrame); err != nil || req.Briefing == nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "expected briefingId and briefing payload")
	}
	if !briefingIDPattern.MatchString(req.BriefingID) {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "briefingId must match [a-zA-Z0-9][a-zA-Z0-9._-]{0,63}")
	}
	storage := sdk.StorageFromContext(ctx)
	if storage == nil {
		return nil, sdk.NewToolError(sdk.CodeStorageUnavailable, "host-mediated KV storage unavailable")
	}
	summary, err := computeSummary(*req.Briefing)
	if err != nil {
		return nil, err
	}
	record := storedBriefingRecord{
		BriefingID: req.BriefingID,
		Briefing:   *req.Briefing,
		Summary:    summary,
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "failed to encode briefing record")
	}
	key := briefingKeyPrefix + req.BriefingID
	entry, err := storage.KVPut(ctx, key, raw, req.ExpectedVersion)
	if err != nil {
		return nil, err
	}
	return json.Marshal(SaveOutput{
		BriefingID:        req.BriefingID,
		Key:               entry.Key,
		Version:           entry.Version,
		SizeBytes:         entry.SizeBytes,
		AverageConfidence: summary.AverageConfidence,
		Digest:            summary.Digest,
		UpdatedAt:         entry.UpdatedAt,
	})
}

func handleGet(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req GetInput
	if err := sdk.DecodeStrictWithLimit(input, &req, maxBriefingFrame); err != nil || !briefingIDPattern.MatchString(req.BriefingID) {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid briefingId")
	}
	storage := sdk.StorageFromContext(ctx)
	if storage == nil {
		return nil, sdk.NewToolError(sdk.CodeStorageUnavailable, "host-mediated KV storage unavailable")
	}
	entry, found, err := storage.KVGet(ctx, briefingKeyPrefix+req.BriefingID)
	if err != nil {
		return nil, err
	}
	if !found {
		return json.Marshal(GetOutput{
			Found:      false,
			BriefingID: req.BriefingID,
		})
	}
	var record storedBriefingRecord
	if err := json.Unmarshal(entry.Value, &record); err != nil {
		return nil, sdk.NewToolError(sdk.CodeStorageUnavailable, "stored briefing payload is corrupt")
	}
	return json.Marshal(GetOutput{
		Found:             true,
		BriefingID:        req.BriefingID,
		Version:           entry.Version,
		UpdatedAt:         entry.UpdatedAt,
		Topic:             record.Summary.Topic,
		Summary:           record.Briefing.Summary,
		SectionCount:      record.Summary.SectionCount,
		CitationCount:     record.Summary.CitationCount,
		AverageConfidence: record.Summary.AverageConfidence,
		Markdown:          record.Summary.Markdown,
	})
}

func handleList(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req ListInput
	if err := sdk.DecodeStrictWithLimit(input, &req, maxBriefingFrame); err != nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid list parameters")
	}
	if req.Prefix != "" && !briefingIDPattern.MatchString(req.Prefix) {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid prefix")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	storage := sdk.StorageFromContext(ctx)
	if storage == nil {
		return nil, sdk.NewToolError(sdk.CodeStorageUnavailable, "host-mediated KV storage unavailable")
	}
	rawItems, err := storage.KVList(ctx, briefingKeyPrefix+req.Prefix, limit)
	if err != nil {
		return nil, err
	}
	items := make([]ListItem, 0, len(rawItems))
	for _, meta := range rawItems {
		bid := strings.TrimPrefix(meta.Key, briefingKeyPrefix)
		item := ListItem{
			BriefingID: bid,
			Key:        meta.Key,
			Topic:      bid,
			Version:    meta.Version,
			UpdatedAt:  meta.UpdatedAt,
		}
		if entry, ok, getErr := storage.KVGet(ctx, meta.Key); getErr == nil && ok {
			var rec storedBriefingRecord
			if json.Unmarshal(entry.Value, &rec) == nil {
				item.Topic = rec.Summary.Topic
				item.SectionCount = rec.Summary.SectionCount
				item.CitationCount = rec.Summary.CitationCount
				item.AverageConfidence = rec.Summary.AverageConfidence
			}
		}
		items = append(items, item)
	}
	return json.Marshal(ListOutput{
		Count: len(items),
		Items: items,
	})
}
