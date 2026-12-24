package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

func sampleSemanticFrame(format string) knowledge.PluginRequest {
	sources := []knowledge.PluginSourceVersion{
		{SourceID: "src-txt", Version: 1, ContentDigest: strings.Repeat("1", 64)},
		{SourceID: "src-xlsx", Version: 2, ContentDigest: strings.Repeat("2", 64)},
		{SourceID: "src-pdf", Version: 3, ContentDigest: strings.Repeat("3", 64)},
		{SourceID: "src-srt", Version: 4, ContentDigest: strings.Repeat("4", 64)},
	}
	binding := knowledge.PluginIndexGeneration{
		ID: "55555555-5555-4555-8555-555555555555", Sources: sources,
		PackageDigest: strings.Repeat("a", 64), ConfigDigest: strings.Repeat("b", 64),
		Format: format, State: "building",
		Budget: knowledge.PluginBudget{MaxBytes: 4096, MaxResults: 20},
	}
	docs := []knowledge.PluginSourceDocument{
		{
			Source: sources[0],
			Document: knowledge.PluginDocument{
				Contract: documentContract, Kind: "txt", InputSHA256: strings.Repeat("c", 64),
				InputBytes: 36, Adapter: "aboard.knowledge.source.txt.v1",
				Units: []knowledge.PluginUnit{
					{ID: "block-000001", Text: "退款政策与售后规则", Location: knowledge.PluginLocation{Kind: "text-lines", Row: 1, Range: "L1-L1;bytes=0:27"}},
				},
			},
		},
		{
			Source: sources[1],
			Document: knowledge.PluginDocument{
				Contract: documentContract, Kind: "xlsx", InputSHA256: strings.Repeat("d", 64),
				InputBytes: 256, Adapter: "aboard.knowledge.source.xlsx.v1",
				Units: []knowledge.PluginUnit{
					{ID: "sheet-01-row-00002", Text: "Invoice billing 199.00", Location: knowledge.PluginLocation{Kind: "xlsx-row", Sheet: "Fees", Range: "A2:B2", Row: 2}},
				},
			},
		},
		{
			Source: sources[2],
			Document: knowledge.PluginDocument{
				Contract: documentContract, Kind: "pdf-text", InputSHA256: strings.Repeat("e", 64),
				InputBytes: 512, Adapter: "aboard.knowledge.source.pdf.v1",
				Units: []knowledge.PluginUnit{
					{ID: "page-1", Text: "Express shipping and delivery SLA", Location: knowledge.PluginLocation{Kind: "pdf-page", PageOrdinal: 1, PageLabel: "A-1"}},
				},
			},
		},
		{
			Source: sources[3],
			Document: knowledge.PluginDocument{
				Contract: documentContract, Kind: "srt", InputSHA256: strings.Repeat("f", 64),
				InputBytes: 128, Adapter: "aboard.knowledge.source.srt.v1",
				Units: []knowledge.PluginUnit{
					{ID: "cue-000001", Text: "发票开票说明", Location: knowledge.PluginLocation{Kind: "subtitle-cue", CueOccurrence: 1, CueID: "1", StartMS: 0, EndMS: 1200}},
				},
			},
		},
	}
	return knowledge.PluginRequest{
		Version: knowledge.PluginProtocolVersion, Operation: "index", Generation: "7",
		PackageDigest: binding.PackageDigest, ConfigurationDigest: binding.ConfigDigest,
		Index: &knowledge.PluginIndexBuildRequest{Generation: binding, Documents: docs},
	}
}

func TestSemanticVecV1DeterminismVectorEncodingAndDecoupledGeneration(t *testing.T) {
	frame := sampleSemanticFrame(formatSemanticVecV1)
	handled, err := handle(context.Background(), frame)
	if err != nil || handled.Status != "ok" || handled.Index == nil {
		t.Fatalf("handle failed: res=%+v err=%v", handled, err)
	}
	if handled.Generation != "7" || handled.Index.GenerationID != frame.Index.Generation.ID ||
		handled.Index.Artifact.GenerationID != frame.Index.Generation.ID {
		t.Fatalf("generation echo mismatch: outer=%q inner=%q", handled.Generation, handled.Index.GenerationID)
	}
	artifact := handled.Index.Artifact
	if artifact.Format != formatSemanticVecV1 || len(artifact.Entries) != 4 {
		t.Fatalf("unexpected artifact: format=%q len=%d", artifact.Format, len(artifact.Entries))
	}
	for _, entry := range artifact.Entries {
		if len(entry.Terms) < 2 || !strings.HasPrefix(entry.Terms[0], vectorTermTag) {
			t.Fatalf("entry %s missing vec1 term: %+v", entry.UnitID, entry.Terms)
		}
		rawVec, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(entry.Terms[0], vectorTermTag))
		if err != nil || len(rawVec) != embeddingDim {
			t.Fatalf("entry %s invalid quantized vector length=%d err=%v", entry.UnitID, len(rawVec), err)
		}
	}
	canonical := artifact
	canonical.Digest = ""
	raw, err := json.Marshal(canonical)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if artifact.Digest != hex.EncodeToString(sum[:]) || handled.Index.IndexDigest != artifact.Digest {
		t.Fatalf("canonical digest mismatch")
	}

	// Reordering submitted documents must yield byte-identical artifact & digest.
	frame.Index.Documents[0], frame.Index.Documents[3] = frame.Index.Documents[3], frame.Index.Documents[0]
	reordered, err := buildIndex(context.Background(), frame)
	if err != nil || !reflect.DeepEqual(reordered.Artifact, artifact) {
		t.Fatalf("document order changed semantic artifact: %v", err)
	}
}

func TestIndexV1EmitsHostCompatibleVerbatimSubstrings(t *testing.T) {
	frame := sampleSemanticFrame(formatIndexV1)
	res, err := buildIndex(context.Background(), frame)
	if err != nil || res.Format != formatIndexV1 {
		t.Fatalf("index-v1 failed: %v", err)
	}
	for _, entry := range res.Artifact.Entries {
		lower := strings.ToLower(entry.Text)
		for _, term := range entry.Terms {
			if strings.HasPrefix(term, vectorTermTag) || !strings.Contains(lower, strings.ToLower(term)) {
				t.Fatalf("index-v1 emitted non-substring term %q for %q", term, entry.Text)
			}
		}
	}
}

func TestSemanticIndexRejectsInvalidInputsAndCancellation(t *testing.T) {
	cases := []struct {
		name string
		edit func(*knowledge.PluginRequest)
		want error
	}{
		{"empty-outer-generation", func(f *knowledge.PluginRequest) { f.Generation = "" }, errIndexBinding},
		{"empty-inner-generation", func(f *knowledge.PluginRequest) { f.Index.Generation.ID = "" }, errIndexBinding},
		{"unsupported-format", func(f *knowledge.PluginRequest) { f.Index.Generation.Format = "terms-v1" }, errIndexBinding},
		{"package-digest-mismatch", func(f *knowledge.PluginRequest) { f.PackageDigest = strings.Repeat("9", 64) }, errIndexBinding},
		{"invalid-location", func(f *knowledge.PluginRequest) { f.Index.Documents[2].Document.Units[0].Location.PageOrdinal = 0 }, errIndexDocument},
		{"byte-budget", func(f *knowledge.PluginRequest) { f.Index.Generation.Budget.MaxBytes = 8 }, errIndexBudget},
		{"unit-budget", func(f *knowledge.PluginRequest) { f.Index.Generation.Budget.MaxResults = 2 }, errIndexBudget},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frame := sampleSemanticFrame(formatSemanticVecV1)
			tc.edit(&frame)
			if _, err := buildIndex(context.Background(), frame); !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
			res, err := handle(context.Background(), frame)
			if err != nil || res.Status != "error" || res.Index != nil {
				t.Fatalf("handle failed to reject atomically: %+v err=%v", res, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := handle(ctx, sampleSemanticFrame(formatSemanticVecV1))
	if err != nil || res.Status != "error" || res.Index != nil || res.Error != context.Canceled.Error() {
		t.Fatalf("canceled semantic index returned unexpected result: %+v err=%v", res, err)
	}
}
