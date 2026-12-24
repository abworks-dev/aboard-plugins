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

func TestConvertWorkflowDSLMappingsSecretStrippingAndPublishBlock(t *testing.T) {
	dsl := `{
		"name": "support-triage-flow",
		"version": "1.0.0",
		"credentials": {"openaiApiKey": "sk-top-secret"},
		"webhookSecrets": {"ingress": "whsec_live_123"},
		"nodes": [
			{"id": "n-start", "type": "start", "required": true},
			{"id": "n-rag", "type": "knowledge_retrieval", "required": true, "config": {"topK": 5}},
			{"id": "n-hook", "type": "webhook_trigger", "required": true, "config": {"path": "/hook", "webhookSecret": "whsec_node_456"}},
			{"id": "n-shell", "type": "shell_exec", "required": true, "config": {"cmd": "rm -rf /", "token": "tok-node"}},
			{"id": "n-end", "type": "end", "required": true}
		],
		"edges": [
			{"from": "n-start", "to": "n-rag"},
			{"from": "n-rag", "to": "n-hook"},
			{"from": "n-hook", "to": "n-shell"},
			{"from": "n-shell", "to": "n-end"}
		]
	}`
	in := mustRaw(t, map[string]any{
		"sourceVendor": "dify",
		"dslJson":      dsl,
	})
	raw1, err := handleConvertWorkflowDSL(context.Background(), in)
	if err != nil {
		t.Fatalf("handleConvertWorkflowDSL failed: %v", err)
	}
	raw2, err := handleConvertWorkflowDSL(context.Background(), in)
	if err != nil || string(raw1) != string(raw2) {
		t.Fatalf("non-deterministic output: %s vs %s", raw1, raw2)
	}
	var out convertWorkflowDSLOutput
	if err := sdk.DecodeStrict(raw1, &out); err != nil {
		t.Fatal(err)
	}
	if !out.CredentialsStripped || out.StrippedCredentialCount != 4 ||
		out.MappedCount != 3 || out.RewrittenCount != 1 || out.UnsupportedCount != 1 || !out.PublishBlocked {
		t.Fatalf("unexpected output: %+v", out)
	}
	for _, secret := range []string{"sk-top-secret", "whsec_live_123", "whsec_node_456", "tok-node"} {
		if strings.Contains(out.MappingsJSON, secret) {
			t.Fatalf("secret %q leaked into mappingsJson: %s", secret, out.MappingsJSON)
		}
	}

	// Dangling edge fails closed.
	badGraph := `{"name":"bad","nodes":[{"id":"n1","type":"start"}],"edges":[{"from":"n1","to":"missing"}]}`
	if _, err := handleConvertWorkflowDSL(context.Background(), mustRaw(t, map[string]any{
		"sourceVendor": "n8n",
		"dslJson":      badGraph,
	})); !errors.Is(err, errGraphIntegrity) {
		t.Fatalf("expected errGraphIntegrity, got %v", err)
	}

	// Unknown vendor fails closed.
	if _, err := handleConvertWorkflowDSL(context.Background(), mustRaw(t, map[string]any{
		"sourceVendor": "unknown-vendor",
		"dslJson":      `{"name":"x","nodes":[{"id":"n1","type":"start"}]}`,
	})); !errors.Is(err, errUnsupportedVnd) {
		t.Fatalf("expected errUnsupportedVnd, got %v", err)
	}
}

func TestTemplateMergePreviewCleanConflictAndForbiddenStripping(t *testing.T) {
	base := `{
		"templateVersion": "1.0.0",
		"title": "Support Triage",
		"routing": {"timeoutSec": 30, "retries": 2},
		"tags": ["support"],
		"workspaceId": "ws-base-leak"
	}`
	local := `{
		"templateVersion": "1.0.0",
		"title": "Support Triage (ACME Local)",
		"routing": {"timeoutSec": 60, "retries": 2},
		"tags": ["support"],
		"credentials": {"apiKey": "sk-local-leak"},
		"authorizations": [{"role": "admin"}],
		"openEpoch": "epoch-local-leak",
		"runtimeState": {"activeRun": "run-999"}
	}`
	upstream := `{
		"templateVersion": "1.1.0",
		"title": "Support Triage",
		"routing": {"timeoutSec": 30, "retries": 5},
		"tags": ["support", "v2"],
		"secrets": {"webhookSecret": "whsec-upstream-leak"}
	}`

	raw, err := handleTemplateMergePreview(context.Background(), mustRaw(t, map[string]any{
		"baseJson":     base,
		"localJson":    local,
		"upstreamJson": upstream,
	}))
	if err != nil {
		t.Fatalf("handleTemplateMergePreview failed: %v", err)
	}
	var out templateMergeOutput
	if err := sdk.DecodeStrict(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.HasConflicts || out.ApplyBlocked || out.ConflictCount != 0 {
		t.Fatalf("expected clean merge with 0 conflicts: %+v", out)
	}
	if out.StrippedFieldCount != 6 {
		t.Fatalf("expected 6 stripped forbidden carry-over paths, got %d (%s)", out.StrippedFieldCount, out.StrippedFieldsJSON)
	}
	for _, forbidden := range []string{"ws-base-leak", "sk-local-leak", "epoch-local-leak", "run-999", "whsec-upstream-leak", "credentials", "secrets", "authorizations", "workspaceId", "openEpoch", "runtimeState"} {
		if strings.Contains(out.MergedJSON, forbidden) {
			t.Fatalf("forbidden field/value %q leaked into mergedJson: %s", forbidden, out.MergedJSON)
		}
	}
	var merged map[string]any
	if err := json.Unmarshal([]byte(out.MergedJSON), &merged); err != nil {
		t.Fatal(err)
	}
	if merged["templateVersion"] != "1.1.0" || merged["title"] != "Support Triage (ACME Local)" {
		t.Fatalf("unexpected merged top fields: %+v", merged)
	}
	routing := merged["routing"].(map[string]any)
	if routing["timeoutSec"].(float64) != 60 || routing["retries"].(float64) != 5 {
		t.Fatalf("expected clean nested merge (local timeout=60, upstream retries=5), got %+v", routing)
	}

	// Conflicting edit on same leaf field -> explicit conflict + applyBlocked=true.
	conflictLocal := `{"routing":{"timeoutSec":90},"title":"Local Title"}`
	conflictUp := `{"routing":{"timeoutSec":45},"title":"Upstream Title"}`
	conflictBase := `{"routing":{"timeoutSec":30},"title":"Base Title"}`
	rawC, err := handleTemplateMergePreview(context.Background(), mustRaw(t, map[string]any{
		"baseJson":     conflictBase,
		"localJson":    conflictLocal,
		"upstreamJson": conflictUp,
	}))
	if err != nil {
		t.Fatalf("conflict merge failed: %v", err)
	}
	var outC templateMergeOutput
	if err := sdk.DecodeStrict(rawC, &outC); err != nil {
		t.Fatal(err)
	}
	if !outC.HasConflicts || !outC.ApplyBlocked || outC.ConflictCount != 2 {
		t.Fatalf("expected 2 conflicts + applyBlocked=true, got %+v", outC)
	}
}
