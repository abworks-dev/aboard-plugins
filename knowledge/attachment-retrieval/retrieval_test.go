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

func baseRetrievalFrame(t *testing.T, format string) knowledge.PluginRequest {
	t.Helper()
	indexPkg := strings.Repeat("1", 64)
	indexCfg := strings.Repeat("2", 64)
	retPkg := strings.Repeat("3", 64)
	retCfg := strings.Repeat("4", 64)
	sources := []knowledge.PluginSourceVersion{
		{SourceID: "source-a", Version: 1, ContentDigest: strings.Repeat("a", 64)},
		{SourceID: "source-b", Version: 2, ContentDigest: strings.Repeat("b", 64)},
	}
	entries := []knowledge.PluginIndexEntry{
		{SourceID: "source-a", Version: 1, UnitID: "u-1", Start: 0, End: len("售后校验 alpha"), Text: "售后校验 alpha", Terms: []string{"售", "后", "校", "验", "alpha"}},
		{SourceID: "source-b", Version: 2, UnitID: "u-2", Start: 0, End: len("退款条款 beta"), Text: "退款条款 beta", Terms: []string{"退", "款", "条", "款", "beta"}},
	}
	artifact := sealArtifact(t, knowledge.PluginIndexArtifact{
		GenerationID: "22222222-2222-4222-8222-222222222222", PackageDigest: indexPkg, ConfigDigest: indexCfg,
		Format: format, Entries: entries,
	})
	return knowledge.PluginRequest{
		Version: knowledge.PluginProtocolVersion, Operation: "retrieval", Generation: "9",
		PackageDigest: retPkg, ConfigurationDigest: retCfg,
		Retrieval: &knowledge.PluginRetrievalRequest{
			WorkspaceID: "ws-1", PrincipalID: "principal-1", Query: "款", Limit: 5,
			Allowed: []knowledge.PluginAllowedSource{{PluginSourceVersion: sources[0]}, {PluginSourceVersion: sources[1]}},
			Generation: knowledge.PluginIndexGeneration{
				ID: "22222222-2222-4222-8222-222222222222", Sources: sources, PackageDigest: indexPkg, ConfigDigest: indexCfg,
				Format: format, State: "published", Budget: knowledge.PluginBudget{MaxBytes: 4096, MaxResults: 10},
			},
			PackageDigest: indexPkg, ConfigDigest: indexCfg,
			Budget: knowledge.PluginBudget{MaxBytes: 4096, MaxResults: 10},
			Index:  artifact,
		},
	}
}

func TestRetrieveTermsAndIndexV1ExactUTF8SpanAndLockSeparation(t *testing.T) {
	for _, format := range []string{"terms-v1", "index-v1"} {
		t.Run(format, func(t *testing.T) {
			frame := baseRetrievalFrame(t, format)
			res, err := handle(context.Background(), frame)
			if err != nil || res.Status != "ok" || res.Retrieval == nil {
				t.Fatalf("handle failed: res=%+v err=%v", res, err)
			}
			if res.Generation != "9" {
				t.Fatalf("outer generation mismatch: got %q want 9", res.Generation)
			}
			out := *res.Retrieval
			if out.GenerationID != "22222222-2222-4222-8222-222222222222" || len(out.Candidates) != 1 {
				t.Fatalf("unexpected candidates: %+v", out)
			}
			c := out.Candidates[0]
			if c.GenerationID != out.GenerationID || c.SourceID != "source-b" || c.Version != 2 || c.UnitID != "u-2" ||
				c.Start != 3 || c.End != 6 || c.Text != "款" || c.Score != 1.0 ||
				c.PackageDigest != frame.Retrieval.PackageDigest || c.ConfigDigest != frame.Retrieval.ConfigDigest {
				t.Fatalf("unexpected candidate metadata or UTF-8 span: %+v", c)
			}
		})
	}
}

func TestRetrieveFiltersRevokedSourcesAndRanksDeterministically(t *testing.T) {
	frame := baseRetrievalFrame(t, "terms-v1")
	frame.Retrieval.Query = "alpha 款"
	// Revoke source-b from allowed set; only source-a may appear.
	frame.Retrieval.Allowed = frame.Retrieval.Allowed[:1]
	out, err := retrieve(context.Background(), frame)
	if err != nil {
		t.Fatalf("retrieve failed: %v", err)
	}
	if len(out.Candidates) != 1 || out.Candidates[0].SourceID != "source-a" || out.Candidates[0].Text != "alpha" || out.Candidates[0].Score != 0.5 {
		t.Fatalf("revoked source leaked or wrong rank: %+v", out.Candidates)
	}
}

func TestRetrieveRejectsTamperedOrStaleInputs(t *testing.T) {
	cases := []struct {
		name string
		edit func(*knowledge.PluginRequest)
		want error
	}{
		{"invalid-outer-generation", func(f *knowledge.PluginRequest) { f.Generation = "" }, errRetrievalBinding},
		{"invalid-inner-generation", func(f *knowledge.PluginRequest) { f.Retrieval.Generation.ID = "" }, errRetrievalBinding},
		{"artifact-generation-mismatch", func(f *knowledge.PluginRequest) { f.Retrieval.Index.GenerationID = "other-gen" }, errRetrievalStale},
		{"outer-inner-package-swap", func(f *knowledge.PluginRequest) { f.Retrieval.PackageDigest = f.PackageDigest }, errRetrievalBinding},
		{"tampered-artifact-digest", func(f *knowledge.PluginRequest) { f.Retrieval.Index.Entries[0].Text = "tampered" }, errRetrievalStale},
		{"unpublished-generation", func(f *knowledge.PluginRequest) { f.Retrieval.Generation.State = "building" }, errRetrievalBinding},
		{"unsupported-format", func(f *knowledge.PluginRequest) {
			f.Retrieval.Generation.Format = "unknown-v9"
			f.Retrieval.Index.Format = "unknown-v9"
			f.Retrieval.Index = sealArtifact(t, f.Retrieval.Index)
		}, errRetrievalBinding},
		{"allowed-digest-drift", func(f *knowledge.PluginRequest) { f.Retrieval.Allowed[1].ContentDigest = strings.Repeat("f", 64) }, errRetrievalStale},
		{"empty-allowed", func(f *knowledge.PluginRequest) { f.Retrieval.Allowed = nil }, errRetrievalRequest},
		{"punctuation-only-query", func(f *knowledge.PluginRequest) { f.Retrieval.Query = "!!!" }, errRetrievalRequest},
		{"byte-budget-exceeded", func(f *knowledge.PluginRequest) { f.Retrieval.Budget.MaxBytes = 4 }, errRetrievalBudget},
		{"limit-out-of-range", func(f *knowledge.PluginRequest) { f.Retrieval.Limit = 51 }, errRetrievalRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frame := baseRetrievalFrame(t, "terms-v1")
			tc.edit(&frame)
			_, err := retrieve(context.Background(), frame)
			if !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
			res, err := handle(context.Background(), frame)
			if err != nil || res.Status != "error" || res.Retrieval != nil {
				t.Fatalf("handle did not fail closed: res=%+v err=%v", res, err)
			}
		})
	}
}

func TestRetrieveHonorsBudgetMaxResultsAndCancellation(t *testing.T) {
	frame := baseRetrievalFrame(t, "terms-v1")
	frame.Retrieval.Query = "alpha 款"
	frame.Retrieval.Budget.MaxResults = 1
	out, err := retrieve(context.Background(), frame)
	if err != nil || len(out.Candidates) != 1 {
		t.Fatalf("MaxResults did not cap candidates: %+v err=%v", out, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := handle(ctx, frame)
	if err != nil || res.Status != "error" || res.Retrieval != nil || res.Error != context.Canceled.Error() {
		t.Fatalf("canceled retrieval returned unexpected result: %+v err=%v", res, err)
	}
}

func TestRetrievePhraseAndMultiHanSpans(t *testing.T) {
	frame := baseRetrievalFrame(t, "terms-v1")
	frame.Retrieval.Query = "退款"
	got, err := retrieve(context.Background(), frame)
	if err != nil || len(got.Candidates) != 1 {
		t.Fatalf("expected 1 hit for 退款, got %+v err=%v", got, err)
	}
	c := got.Candidates[0]
	if c.Text != "退款" || c.Start != 0 || c.End != len("退款") {
		t.Fatalf("expected full CJK phrase span 退款 [0:%d], got %q [%d:%d]", len("退款"), c.Text, c.Start, c.End)
	}
}
