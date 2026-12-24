package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

func mixedFrame() knowledge.PluginRequest {
	sources := []knowledge.PluginSourceVersion{
		{SourceID: "text-source", Version: 2, ContentDigest: strings.Repeat("b", 64)},
		{SourceID: "srt-source", Version: 3, ContentDigest: strings.Repeat("c", 64)},
	}
	binding := knowledge.PluginIndexGeneration{
		ID: "generation-1", Sources: sources, PackageDigest: strings.Repeat("d", 64),
		ConfigDigest: strings.Repeat("e", 64), Format: "terms-v1", State: "building",
		Budget: knowledge.PluginBudget{MaxBytes: 64, MaxResults: 3},
	}
	text := knowledge.PluginDocument{
		Contract: documentContract, Kind: "existing", InputSHA256: strings.Repeat("a", 64),
		InputBytes: 5, Adapter: "text/1", Units: []knowledge.PluginUnit{
			{ID: "text-1", Text: "Alert", Location: knowledge.PluginLocation{Kind: "existing-text"}},
		},
	}
	srt := knowledge.PluginDocument{
		Contract: documentContract, Kind: "srt", InputSHA256: strings.Repeat("f", 64),
		InputBytes: 100, Adapter: "srt/1", Units: []knowledge.PluginUnit{
			{ID: "cue-2", Text: "！", Location: knowledge.PluginLocation{Kind: "subtitle-cue", CueOccurrence: 2, CueID: "7", StartMS: 1000, EndMS: 2000}},
			{ID: "cue-1", Text: "退款 A1！", Location: knowledge.PluginLocation{Kind: "subtitle-cue", CueOccurrence: 1, CueID: "7", EndMS: 1000}},
		},
	}
	return knowledge.PluginRequest{
		Version: knowledge.PluginProtocolVersion, Operation: "index", Generation: binding.ID,
		PackageDigest: binding.PackageDigest, ConfigurationDigest: binding.ConfigDigest,
		Index: &knowledge.PluginIndexBuildRequest{Generation: binding, Documents: []knowledge.PluginSourceDocument{
			{Source: sources[0], Document: text}, {Source: sources[1], Document: srt},
		}},
	}
}

func TestTermsV1PreservesProvenanceAndDigest(t *testing.T) {
	frame := mixedFrame()
	result, err := buildIndex(context.Background(), frame)
	if err != nil || result.State != "ready" || !reflect.DeepEqual(result.Sources, frame.Index.Generation.Sources) {
		t.Fatalf("index did not preserve the generation: %v", err)
	}
	want := []knowledge.PluginIndexEntry{
		{SourceID: "srt-source", Version: 3, UnitID: "cue-1", End: len("退款 A1！"), Text: "退款 A1！", Terms: []string{"退", "款", "a1"}},
		{SourceID: "srt-source", Version: 3, UnitID: "cue-2", End: len("！"), Text: "！"},
		{SourceID: "text-source", Version: 2, UnitID: "text-1", End: len("Alert"), Text: "Alert", Terms: []string{"alert"}},
	}
	if !reflect.DeepEqual(result.Artifact.Entries, want) {
		t.Fatal("index changed sorted entries, token order, source identity or UTF-8 span")
	}
	canonical := result.Artifact
	canonical.Digest = ""
	raw, err := json.Marshal(canonical)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if result.IndexDigest != hex.EncodeToString(sum[:]) || result.IndexDigest != result.Artifact.Digest {
		t.Fatal("index digest does not match the canonical terms-v1 artifact")
	}
	frame.Index.Documents[0], frame.Index.Documents[1] = frame.Index.Documents[1], frame.Index.Documents[0]
	reordered, err := buildIndex(context.Background(), frame)
	if err != nil || !reflect.DeepEqual(result.Artifact, reordered.Artifact) {
		t.Fatalf("document submission order changed the artifact: %v", err)
	}
}

func TestIndexRejectsInvalidDocumentsAndBudgetsAtomically(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*knowledge.PluginRequest)
		want error
	}{
		{"invalid outer generation", func(f *knowledge.PluginRequest) { f.Generation = "" }, errIndexBinding},
		{"invalid inner generation", func(f *knowledge.PluginRequest) { f.Index.Generation.ID = "" }, errIndexBinding},
		{"package digest mismatch", func(f *knowledge.PluginRequest) { f.PackageDigest = strings.Repeat("9", 64) }, errIndexBinding},
		{"source digest mismatch", func(f *knowledge.PluginRequest) { f.Index.Documents[0].Source.ContentDigest = strings.Repeat("f", 64) }, errIndexBinding},
		{"duplicate document", func(f *knowledge.PluginRequest) { f.Index.Documents[1] = f.Index.Documents[0] }, errIndexBinding},
		{"missing source", func(f *knowledge.PluginRequest) { f.Index.Documents = f.Index.Documents[:1] }, errIndexBinding},
		{"existing text has foreign location", func(f *knowledge.PluginRequest) { f.Index.Documents[0].Document.Units[0].Location.Row = 1 }, errIndexDocument},
		{"subtitle end at zero", func(f *knowledge.PluginRequest) { f.Index.Documents[1].Document.Units[1].Location.EndMS = 0 }, errIndexDocument},
		{"subtitle occurrence duplicated", func(f *knowledge.PluginRequest) { f.Index.Documents[1].Document.Units[1].Location.CueOccurrence = 2 }, errIndexDocument},
		{"duplicate unit id", func(f *knowledge.PluginRequest) { f.Index.Documents[1].Document.Units[1].ID = "cue-2" }, errIndexDocument},
		{"text byte budget", func(f *knowledge.PluginRequest) { f.Index.Generation.Budget.MaxBytes = 4 }, errIndexBudget},
		{"unit budget", func(f *knowledge.PluginRequest) { f.Index.Generation.Budget.MaxResults = 2 }, errIndexBudget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := mixedFrame()
			tc.edit(&frame)
			_, err := buildIndex(context.Background(), frame)
			if !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
			result, err := handle(context.Background(), frame)
			if err != nil || result.Status != "error" || result.Index != nil {
				t.Fatal("index emitted a partial result")
			}
		})
	}
}

func TestIndexAcceptsVTTWithoutCueIDAndHonorsCancellation(t *testing.T) {
	frame := mixedFrame()
	doc := &frame.Index.Documents[1].Document
	doc.Kind = "vtt"
	doc.Units[0].Location.CueID = ""
	if result, err := buildIndex(context.Background(), frame); err != nil || result.State != "ready" {
		t.Fatalf("valid VTT subtitle locations rejected: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if result, err := handle(ctx, frame); err != nil || result.Status != "error" || result.Index != nil || result.Error != context.Canceled.Error() {
		t.Fatal("canceled index published an artifact")
	}
}

func TestIndexAcceptsTxtXlsxPDFAndIndexV1Format(t *testing.T) {
	sources := []knowledge.PluginSourceVersion{
		{SourceID: "txt-source", Version: 1, ContentDigest: strings.Repeat("1", 64)},
		{SourceID: "xlsx-source", Version: 1, ContentDigest: strings.Repeat("2", 64)},
		{SourceID: "pdf-source", Version: 1, ContentDigest: strings.Repeat("3", 64)},
	}
	binding := knowledge.PluginIndexGeneration{
		ID: "11111111-1111-4111-8111-111111111111", Sources: sources, PackageDigest: strings.Repeat("d", 64),
		ConfigDigest: strings.Repeat("e", 64), Format: formatIndexV1, State: "building",
		Budget: knowledge.PluginBudget{MaxBytes: 1024, MaxResults: 10},
	}
	docs := []knowledge.PluginSourceDocument{
		{
			Source: sources[0],
			Document: knowledge.PluginDocument{
				Contract: documentContract, Kind: "txt", InputSHA256: strings.Repeat("4", 64),
				InputBytes: 24, Adapter: "aboard.knowledge.source.txt.v1",
				Units: []knowledge.PluginUnit{
					{ID: "block-000001", Text: "退款说明 line 1", Location: knowledge.PluginLocation{Kind: "text-lines", Row: 1, Range: "L1-L2;bytes=0:24"}},
				},
			},
		},
		{
			Source: sources[1],
			Document: knowledge.PluginDocument{
				Contract: documentContract, Kind: "xlsx", InputSHA256: strings.Repeat("5", 64),
				InputBytes: 512, Adapter: "aboard.knowledge.source.xlsx.v1",
				Units: []knowledge.PluginUnit{
					{ID: "sheet-01-row-00002", Text: "SKU-1 | 299", Location: knowledge.PluginLocation{Kind: "xlsx-row", Sheet: "Pricing", Range: "A2:B2", Row: 2}},
				},
			},
		},
		{
			Source: sources[2],
			Document: knowledge.PluginDocument{
				Contract: documentContract, Kind: "pdf-text", InputSHA256: strings.Repeat("6", 64),
				InputBytes: 1024, Adapter: "aboard.knowledge.source.pdf.v1",
				Units: []knowledge.PluginUnit{
					{ID: "page-1", Text: "Intro", Location: knowledge.PluginLocation{Kind: "pdf-page", PageOrdinal: 1, PageLabel: "i"}},
					{ID: "page-2", Text: "Policy", Location: knowledge.PluginLocation{Kind: "pdf-page", PageOrdinal: 2}},
				},
			},
		},
	}
	frame := knowledge.PluginRequest{
		Version: knowledge.PluginProtocolVersion, Operation: "index", Generation: "7",
		PackageDigest: binding.PackageDigest, ConfigurationDigest: binding.ConfigDigest,
		Index: &knowledge.PluginIndexBuildRequest{Generation: binding, Documents: docs},
	}
	handled, err := handle(context.Background(), frame)
	if err != nil || handled.Status != "ok" || handled.Index == nil {
		t.Fatalf("handle failed for distinct outer/inner generation: res=%+v err=%v", handled, err)
	}
	if handled.Generation != "7" || handled.Index.GenerationID != binding.ID || handled.Index.Artifact.GenerationID != binding.ID {
		t.Fatalf("generation echo mismatch: outer=%q inner=%q artifact=%q", handled.Generation, handled.Index.GenerationID, handled.Index.Artifact.GenerationID)
	}
	result := *handled.Index
	if result.Format != formatIndexV1 || result.Artifact.Format != formatIndexV1 || len(result.Artifact.Entries) != 4 {
		t.Fatalf("unexpected result: format=%q entries=%d", result.Format, len(result.Artifact.Entries))
	}

	// Negative checks for new document kinds and format.
	for _, tc := range []struct {
		name string
		edit func(*knowledge.PluginRequest)
		want error
	}{
		{"unsupported format", func(f *knowledge.PluginRequest) { f.Index.Generation.Format = "terms-v2" }, errIndexBinding},
		{"txt foreign sheet", func(f *knowledge.PluginRequest) { f.Index.Documents[0].Document.Units[0].Location.Sheet = "S1" }, errIndexDocument},
		{"xlsx missing sheet", func(f *knowledge.PluginRequest) { f.Index.Documents[1].Document.Units[0].Location.Sheet = "" }, errIndexDocument},
		{"pdf zero page ordinal", func(f *knowledge.PluginRequest) { f.Index.Documents[2].Document.Units[0].Location.PageOrdinal = 0 }, errIndexDocument},
		{"pdf control char in label", func(f *knowledge.PluginRequest) { f.Index.Documents[2].Document.Units[0].Location.PageLabel = "A\x001" }, errIndexDocument},
		{"pdf foreign row", func(f *knowledge.PluginRequest) { f.Index.Documents[2].Document.Units[0].Location.Row = 1 }, errIndexDocument},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copyFrame := frame
			copyIndex := *frame.Index
			copyDocs := append([]knowledge.PluginSourceDocument(nil), frame.Index.Documents...)
			for i := range copyDocs {
				copyDocs[i].Document.Units = append([]knowledge.PluginUnit(nil), copyDocs[i].Document.Units...)
			}
			copyIndex.Documents = copyDocs
			copyFrame.Index = &copyIndex
			tc.edit(&copyFrame)
			if _, err := buildIndex(context.Background(), copyFrame); !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
		})
	}
}
