package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

func mustRaw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPrepareQueryAllowlistAndFailClosed(t *testing.T) {
	in := mustRaw(t, map[string]any{
		"instanceId":        "ext-ragflow-prod",
		"resourceId":        "kb-support-docs",
		"workspaceId":       "ws-alpha",
		"query":             "  warranty refund policy  ",
		"limit":             5,
		"allowedFieldsJson": `["lang","category"]`,
		"filtersJson":       `{"category":"after-sales","lang":"zh-CN"}`,
	})
	raw1, err := handlePrepareQuery(context.Background(), in)
	if err != nil {
		t.Fatalf("handlePrepareQuery failed: %v", err)
	}
	raw2, err := handlePrepareQuery(context.Background(), in)
	if err != nil || string(raw1) != string(raw2) {
		t.Fatalf("non-deterministic prepare-query output: %s vs %s", raw1, raw2)
	}
	var out prepareQueryOutput
	if err := sdk.DecodeStrict(raw1, &out); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if out.AllowedFieldCount != 2 || out.AppliedFilterCount != 2 || !validSHA256Hex(out.RequestDigest) {
		t.Fatalf("unexpected output: %+v", out)
	}
	if !strings.Contains(out.CanonicalRequestJSON, `"query":"warranty refund policy"`) {
		t.Fatalf("canonical query not trimmed: %s", out.CanonicalRequestJSON)
	}

	negatives := []struct {
		name string
		body map[string]any
		want error
	}{
		{
			"secret-in-filters",
			map[string]any{
				"instanceId": "i1", "resourceId": "r1", "workspaceId": "ws-1", "query": "q", "limit": 5,
				"allowedFieldsJson": `["lang"]`,
				"filtersJson":       `{"apiKey":"sk-secret"}`,
			},
			errForbiddenField,
		},
		{
			"authorization-in-allowedFields",
			map[string]any{
				"instanceId": "i1", "resourceId": "r1", "workspaceId": "ws-1", "query": "q", "limit": 5,
				"allowedFieldsJson": `["authorization"]`,
				"filtersJson":       `{}`,
			},
			errForbiddenField,
		},
		{
			"cookie-in-filters",
			map[string]any{
				"instanceId": "i1", "resourceId": "r1", "workspaceId": "ws-1", "query": "q", "limit": 5,
				"allowedFieldsJson": `["lang"]`,
				"filtersJson":       `{"cookie":"sid=123"}`,
			},
			errForbiddenField,
		},
		{
			"cross-workspace-filter",
			map[string]any{
				"instanceId": "i1", "resourceId": "r1", "workspaceId": "ws-1", "query": "q", "limit": 5,
				"allowedFieldsJson": `["lang"]`,
				"filtersJson":       `{"workspaceId":"ws-other"}`,
			},
			errForbiddenField,
		},
		{
			"undeclared-filter",
			map[string]any{
				"instanceId": "i1", "resourceId": "r1", "workspaceId": "ws-1", "query": "q", "limit": 5,
				"allowedFieldsJson": `["lang"]`,
				"filtersJson":       `{"category":"unlisted"}`,
			},
			errUndeclared,
		},
		{
			"nested-object-smuggling",
			map[string]any{
				"instanceId": "i1", "resourceId": "r1", "workspaceId": "ws-1", "query": "q", "limit": 5,
				"allowedFieldsJson": `["lang"]`,
				"filtersJson":       `{"lang":{"token":"sneaky"}}`,
			},
			errForbiddenField,
		},
	}
	for _, tc := range negatives {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := handlePrepareQuery(context.Background(), mustRaw(t, tc.body)); !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
		})
	}
}

func TestVerifyResultCitationsCluesRevocationAndDrift(t *testing.T) {
	digestA := strings.Repeat("a", 64)
	hits := []upstreamHit{
		{InstanceID: "inst-1", ResourceID: "res-1", SourceID: "src-pinned", Version: "v2026.12", ContentDigest: digestA, UnitID: "u-1", Snippet: "Pinned warranty policy", Score: 0.91},
		{InstanceID: "inst-1", ResourceID: "res-1", SourceID: "src-unver", Version: "", UnitID: "u-2", Snippet: "Unversioned upstream clue", Score: 0.72},
		{InstanceID: "inst-1", ResourceID: "res-1", SourceID: "src-revoked", Version: "v2026.12", UnitID: "u-3", Snippet: "Revoked secret doc", Score: 0.99},
		{InstanceID: "inst-1", ResourceID: "res-1", SourceID: "src-pinned", Version: "v2025.01", UnitID: "u-4", Snippet: "Stale drifted version", Score: 0.88},
	}
	hitsBytes, _ := json.Marshal(hits)
	in := mustRaw(t, map[string]any{
		"instanceId":           "inst-1",
		"resourceId":           "res-1",
		"expectedVersion":      "v2026.12",
		"allowedSourceIdsJson": `["src-pinned","src-unver"]`,
		"hitsJson":             string(hitsBytes),
	})
	raw, err := handleVerifyResult(context.Background(), in)
	if err != nil {
		t.Fatalf("handleVerifyResult failed: %v", err)
	}
	var out verifyResultOutput
	if err := sdk.DecodeStrict(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.VerifiableCount != 1 || out.UnverifiedClueCount != 1 || out.RevokedExcludedCount != 1 || out.VersionDriftRejectedCount != 1 {
		t.Fatalf("unexpected counts: %+v", out)
	}
	var verified []verifiedHit
	if err := json.Unmarshal([]byte(out.VerifiedHitsJSON), &verified); err != nil {
		t.Fatal(err)
	}
	if len(verified) != 2 {
		t.Fatalf("expected 2 verified hits, got %d", len(verified))
	}
	if verified[0].Classification != "verifiable_citation" || !verified[0].PromotableToCitation || verified[0].SourceID != "src-pinned" {
		t.Fatalf("first hit should be verifiable_citation: %+v", verified[0])
	}
	if verified[1].Classification != "unverified_clue" || verified[1].PromotableToCitation || verified[1].SourceID != "src-unver" {
		t.Fatalf("second hit must remain unverified_clue: %+v", verified[1])
	}

	// Mismatched instanceId must fail closed.
	badHits, _ := json.Marshal([]upstreamHit{{InstanceID: "inst-other", ResourceID: "res-1", SourceID: "src-pinned", Version: "v2026.12", UnitID: "u-1", Snippet: "bad", Score: 0.5}})
	badIn := mustRaw(t, map[string]any{
		"instanceId": "inst-1", "resourceId": "res-1", "expectedVersion": "v2026.12",
		"allowedSourceIdsJson": `["src-pinned"]`, "hitsJson": string(badHits),
	})
	if _, err := handleVerifyResult(context.Background(), badIn); !errors.Is(err, errBindingDrift) {
		t.Fatalf("expected errBindingDrift, got %v", err)
	}
}

func TestConvertDSLBlocksEachRequiredUnmappedStep(t *testing.T) {
	for _, tc := range []struct {
		vendor, kind, class string
	}{
		{"dify", "dify_dataset_sync", "vendor_specific"},
		{"ragflow", "ragflow_graphrag", "vendor_specific"},
		{"dify", "reranker", "rewrite_required"},
		{"ragflow", "unknown_step", "unsupported"},
		{"dify", "txt_parser", "mappable"},
	} {
		for _, mode := range []string{"default", "required", "optional"} {
			t.Run(tc.kind+"/"+mode, func(t *testing.T) {
				step := map[string]any{"id": "s1", "kind": tc.kind}
				if mode != "default" {
					step["required"] = mode == "required"
				}
				dsl := mustRaw(t, map[string]any{"name": "test", "steps": []any{step}})
				raw, err := handleConvertDSL(context.Background(), mustRaw(t, map[string]any{
					"sourceVendor": tc.vendor, "dslJson": string(dsl),
				}))
				if err != nil {
					t.Fatal(err)
				}
				var out convertDSLOutput
				if err := sdk.DecodeStrict(raw, &out); err != nil {
					t.Fatal(err)
				}
				var diff dslDiffDocument
				if err := sdk.DecodeStrict([]byte(out.DiffJSON), &diff); err != nil {
					t.Fatal(err)
				}
				want := mode != "optional" && tc.class != "mappable"
				if len(diff.Entries) != 1 || diff.Entries[0].Classification != tc.class ||
					diff.PublishBlocked != want || out.PublishBlocked != want {
					t.Fatalf("expected %s publishBlocked=%v, got diff=%v response=%v", tc.class, want, diff.PublishBlocked, out.PublishBlocked)
				}
			})
		}
	}
}

func TestConvertKnowledgeDSLClassificationStrippingAndPublishBlock(t *testing.T) {
	dsl := `{
		"name": "support-kb-pipeline",
		"credentials": {"apiKey": "sk-live-top"},
		"steps": [
			{"id": "s1", "kind": "pdf_parser", "required": true, "config": {"maxPages": 50}},
			{"id": "s2", "kind": "reranker", "required": true, "config": {"topK": 5, "headers": {"Authorization": "Bearer secret-val"}}},
			{"id": "s3", "kind": "ragflow_raptor", "required": false, "config": {"depth": 2}},
			{"id": "s4", "kind": "arbitrary_python", "required": true, "config": {"token": "tok-123", "script": "print(1)"}}
		]
	}`
	raw, err := handleConvertDSL(context.Background(), mustRaw(t, map[string]any{
		"sourceVendor": "ragflow",
		"dslJson":      dsl,
	}))
	if err != nil {
		t.Fatalf("handleConvertDSL failed: %v", err)
	}
	var out convertDSLOutput
	if err := sdk.DecodeStrict(raw, &out); err != nil {
		t.Fatal(err)
	}
	if !out.CredentialsStripped || out.StrippedCredentialCount != 3 ||
		out.MappableCount != 1 || out.RewriteRequiredCount != 1 ||
		out.VendorSpecificCount != 1 || out.UnsupportedCount != 1 || !out.PublishBlocked {
		t.Fatalf("unexpected convert-dsl output: %+v", out)
	}
	if strings.Contains(out.DiffJSON, "sk-live-top") || strings.Contains(out.DiffJSON, "secret-val") || strings.Contains(out.DiffJSON, "tok-123") {
		t.Fatalf("credential leaked into diffJson: %s", out.DiffJSON)
	}

	// Optional unsupported step does NOT block publish; supported pipeline is unblocked.
	dslUnblocked := `{
		"name": "clean-dify-kb",
		"steps": [
			{"id": "s1", "kind": "txt_parser", "required": true},
			{"id": "s2", "kind": "semantic_index", "required": true},
			{"id": "s3", "kind": "arbitrary_python", "required": false}
		]
	}`
	raw2, err := handleConvertDSL(context.Background(), mustRaw(t, map[string]any{
		"sourceVendor": "dify",
		"dslJson":      dslUnblocked,
	}))
	if err != nil {
		t.Fatalf("handleConvertDSL unblocked failed: %v", err)
	}
	var out2 convertDSLOutput
	if err := sdk.DecodeStrict(raw2, &out2); err != nil {
		t.Fatal(err)
	}
	if out2.PublishBlocked || out2.CredentialsStripped || out2.MappableCount != 2 || out2.UnsupportedCount != 1 {
		t.Fatalf("unexpected unblocked output: %+v", out2)
	}
}
