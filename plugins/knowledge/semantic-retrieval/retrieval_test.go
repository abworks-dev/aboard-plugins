package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

func sealArtifact(t *testing.T, artifact knowledge.PluginIndexArtifact) knowledge.PluginIndexArtifact {
	t.Helper()
	artifact.Digest = ""
	raw, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	artifact.Digest = hex.EncodeToString(sum[:])
	return artifact
}

func buildSemanticEntry(t *testing.T, format, srcID string, ver int64, unitID, text string) knowledge.PluginIndexEntry {
	t.Helper()
	lex, err := tokenizeTerms(context.Background(), text)
	if err != nil {
		t.Fatal(err)
	}
	terms := lex
	if format == formatSemanticVecV1 {
		vec, err := embedUnit(context.Background(), text)
		if err != nil {
			t.Fatal(err)
		}
		terms = append([]string{encodeVectorTerm(vec)}, lex...)
	}
	return knowledge.PluginIndexEntry{
		SourceID: srcID, Version: ver, UnitID: unitID,
		Start: 0, End: len(text), Text: text, Terms: terms,
	}
}

func baseSemanticFrame(t *testing.T, format, query string) knowledge.PluginRequest {
	t.Helper()
	indexPkg := strings.Repeat("1", 64)
	indexCfg := strings.Repeat("2", 64)
	retPkg := strings.Repeat("3", 64)
	retCfg := strings.Repeat("4", 64)
	sources := []knowledge.PluginSourceVersion{
		{SourceID: "src-refund", Version: 1, ContentDigest: strings.Repeat("a", 64)},
		{SourceID: "src-billing", Version: 2, ContentDigest: strings.Repeat("b", 64)},
		{SourceID: "src-shipping", Version: 3, ContentDigest: strings.Repeat("c", 64)},
	}
	entries := []knowledge.PluginIndexEntry{
		buildSemanticEntry(t, format, "src-refund", 1, "u-1", "退款政策：签收后三十日内可申请赔付"),
		buildSemanticEntry(t, format, "src-billing", 2, "u-2", "发票与账单开票指南，支持电子收据"),
		buildSemanticEntry(t, format, "src-shipping", 3, "u-3", "Express courier delivery and warehouse dispatch"),
	}
	genID := "66666666-6666-4666-8666-666666666666"
	artifact := sealArtifact(t, knowledge.PluginIndexArtifact{
		GenerationID: genID, PackageDigest: indexPkg, ConfigDigest: indexCfg,
		Format: format, Entries: entries,
	})
	return knowledge.PluginRequest{
		Version: knowledge.PluginProtocolVersion, Operation: "retrieval", Generation: "11",
		PackageDigest: retPkg, ConfigurationDigest: retCfg,
		Retrieval: &knowledge.PluginRetrievalRequest{
			WorkspaceID: "ws-sem", PrincipalID: "principal-sem", Query: query, Limit: 5,
			Allowed: []knowledge.PluginAllowedSource{
				{PluginSourceVersion: sources[0]},
				{PluginSourceVersion: sources[1]},
				{PluginSourceVersion: sources[2]},
			},
			Generation: knowledge.PluginIndexGeneration{
				ID: genID, Sources: sources, PackageDigest: indexPkg, ConfigDigest: indexCfg,
				Format: format, State: "published", Budget: knowledge.PluginBudget{MaxBytes: 8192, MaxResults: 10},
			},
			PackageDigest: indexPkg, ConfigDigest: indexCfg,
			Budget: knowledge.PluginBudget{MaxBytes: 8192, MaxResults: 10},
			Index:  artifact,
		},
	}
}

func TestSemanticRetrievalCrossLingualFuzzyAndExactCitations(t *testing.T) {
	for _, format := range []string{formatSemanticVecV1, formatIndexV1} {
		t.Run(format+"/cross-lingual-billing-hits-chinese-invoice", func(t *testing.T) {
			frame := baseSemanticFrame(t, format, "billing invoice")
			res, err := handle(context.Background(), frame)
			if err != nil || res.Status != "ok" || res.Retrieval == nil {
				t.Fatalf("handle failed: res=%+v err=%v", res, err)
			}
			if res.Generation != "11" || res.Retrieval.GenerationID != frame.Retrieval.Generation.ID {
				t.Fatalf("generation echo mismatch: outer=%q inner=%q", res.Generation, res.Retrieval.GenerationID)
			}
			cands := res.Retrieval.Candidates
			if len(cands) == 0 || cands[0].SourceID != "src-billing" {
				t.Fatalf("expected top hit src-billing for 'billing invoice', got %+v", cands)
			}
			c := cands[0]
			unitText := frame.Retrieval.Index.Entries[1].Text
			if c.Text != unitText[c.Start:c.End] || c.GenerationID != frame.Retrieval.Generation.ID ||
				c.PackageDigest != frame.Retrieval.PackageDigest || c.ConfigDigest != frame.Retrieval.ConfigDigest {
				t.Fatalf("invalid citation span or lock binding: %+v", c)
			}
		})

		t.Run(format+"/synonym-return-hits-chinese-refund", func(t *testing.T) {
			frame := baseSemanticFrame(t, format, "refunding return")
			out, err := retrieve(context.Background(), frame)
			if err != nil || len(out.Candidates) == 0 || out.Candidates[0].SourceID != "src-refund" {
				t.Fatalf("expected top hit src-refund for 'refunding return', got %+v err=%v", out, err)
			}
		})

		t.Run(format+"/cjk-shipping-hits-english-courier", func(t *testing.T) {
			frame := baseSemanticFrame(t, format, "物流发货")
			out, err := retrieve(context.Background(), frame)
			if err != nil || len(out.Candidates) == 0 || out.Candidates[0].SourceID != "src-shipping" {
				t.Fatalf("expected top hit src-shipping for '物流发货', got %+v err=%v", out, err)
			}
		})
	}
}

func TestSemanticRetrievalRevocationAndSecurityNegatives(t *testing.T) {
	// Revoking src-billing must exclude it completely.
	frame := baseSemanticFrame(t, formatSemanticVecV1, "billing invoice")
	frame.Retrieval.Allowed = []knowledge.PluginAllowedSource{
		frame.Retrieval.Allowed[0],
		frame.Retrieval.Allowed[2],
	}
	out, err := retrieve(context.Background(), frame)
	if err != nil {
		t.Fatalf("retrieve failed: %v", err)
	}
	for _, c := range out.Candidates {
		if c.SourceID == "src-billing" {
			t.Fatalf("revoked source src-billing leaked: %+v", c)
		}
	}

	cases := []struct {
		name string
		edit func(*knowledge.PluginRequest)
		want error
	}{
		{"outer-inner-package-swap", func(f *knowledge.PluginRequest) { f.Retrieval.PackageDigest = f.PackageDigest }, errRetrievalBinding},
		{"tampered-vector-term", func(f *knowledge.PluginRequest) {
			f.Retrieval.Index.Entries[0].Terms[0] = "vec1:AAAA"
			f.Retrieval.Index = sealArtifact(t, f.Retrieval.Index)
		}, errRetrievalStale},
		{"tampered-artifact-digest", func(f *knowledge.PluginRequest) { f.Retrieval.Index.Digest = strings.Repeat("f", 64) }, errRetrievalStale},
		{"unsupported-format", func(f *knowledge.PluginRequest) {
			f.Retrieval.Generation.Format = "terms-v1"
			f.Retrieval.Index.Format = "terms-v1"
			f.Retrieval.Index = sealArtifact(t, f.Retrieval.Index)
		}, errRetrievalBinding},
		{"empty-outer-generation", func(f *knowledge.PluginRequest) { f.Generation = "" }, errRetrievalBinding},
		{"byte-budget-exceeded", func(f *knowledge.PluginRequest) { f.Retrieval.Budget.MaxBytes = 4 }, errRetrievalBudget},
		{"query-over-8kib-rejected", func(f *knowledge.PluginRequest) { f.Retrieval.Query = strings.Repeat("a", maxQueryBytes+1) }, errRetrievalRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := baseSemanticFrame(t, formatSemanticVecV1, "billing invoice")
			tc.edit(&f)
			if _, err := retrieve(context.Background(), f); !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
			res, err := handle(context.Background(), f)
			if err != nil || res.Status != "error" || res.Retrieval != nil {
				t.Fatalf("handle did not fail closed: res=%+v err=%v", res, err)
			}
		})
	}

	// Verify 6 KiB query (> old 4096 cap, <= 8192) succeeds cleanly.
	longQuery := "billing invoice " + strings.Repeat("note ", 1200)
	if len(longQuery) <= 4096 || len(longQuery) > maxQueryBytes {
		t.Fatalf("expected longQuery in (4096, 8192], got %d", len(longQuery))
	}
	fLong := baseSemanticFrame(t, formatSemanticVecV1, longQuery)
	outLong, err := retrieve(context.Background(), fLong)
	if err != nil || len(outLong.Candidates) == 0 {
		t.Fatalf("expected 6 KiB query to succeed, got out=%+v err=%v", outLong, err)
	}
}
