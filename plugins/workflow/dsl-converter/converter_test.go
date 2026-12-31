package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/dsl"
)

const testWireOpID = "0123456789abcdef0123456789abcdef"

func loadManifestForTest(t *testing.T) sdk.Manifest {
	t.Helper()
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m sdk.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m.Platform = "windows-amd64"
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest validation failed: %v", err)
	}
	if m.EffectiveMaxFrameBytes() != maxConverterFrameBytes {
		t.Fatalf("expected maxFrameBytes=%d, got %d", maxConverterFrameBytes, m.EffectiveMaxFrameBytes())
	}
	if m.AllowsNetwork() {
		t.Fatal("dsl-converter must keep permissions.network=false")
	}
	return m
}

func actionByID(t *testing.T, m sdk.Manifest, id string) sdk.Action {
	t.Helper()
	for _, a := range m.Actions {
		if a.ID == id {
			return a
		}
	}
	t.Fatalf("missing action %s", id)
	return sdk.Action{}
}

func exchangeAction(t *testing.T, action sdk.Action, input any) (json.RawMessage, error) {
	t.Helper()
	inBytes, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	hostToPluginR, hostToPluginW := io.Pipe()
	pluginToHostR, pluginToHostW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- sdk.ServeWithOptions(context.Background(), hostToPluginR, pluginToHostW, handlers, sdk.ServeOptions{
			MaxFrameBytes: maxConverterFrameBytes,
		})
		_ = pluginToHostW.Close()
	}()
	out, err := sdk.ExchangeWithOptions(context.Background(), pluginToHostR, hostToPluginW, action, testWireOpID, inBytes, sdk.ExchangeOptions{
		MaxFrameBytes: maxConverterFrameBytes,
	})
	_ = hostToPluginW.Close()
	_ = pluginToHostR.Close()
	serveErr := <-done
	if err == nil && serveErr != nil {
		t.Fatalf("serve failed after successful exchange: %v", serveErr)
	}
	return out, err
}

func TestConvertRealDifyYAMLWorkflowToValidWorkflow2(t *testing.T) {
	manifest := loadManifestForTest(t)
	convertAction := actionByID(t, manifest, "dsl.convert-workflow")

	difyYAML := `
app:
  name: "Enterprise Research Desk"
  description: "Dify YAML workflow with RAG, branch, LLM, iteration, approval, and secret stripping"
  mode: workflow
workflow:
  credentials:
    openaiApiKey: "sk-live-dify-secret-999"
  graph:
    nodes:
      - id: "1710000000001"
        position:
          x: 100
          y: 200
        data:
          type: start
          title: "Start"
          variables:
            - variable: query
              label: "Research Query"
              type: text-input
              required: true
            - variable: items
              label: "Batch Items"
              type: array
              required: false
      - id: "1710000000002"
        position:
          x: 340
          y: 200
        data:
          type: knowledge-retrieval
          title: "Retrieve Knowledge"
          query_variable_selector: ["1710000000001", "query"]
          dataset_ids: ["ds-core"]
          top_k: 6
      - id: "1710000000003"
        position:
          x: 580
          y: 200
        data:
          type: if-else
          title: "Has Context"
          cases:
            - case_id: "has_hits"
              conditions:
                - variable_selector: ["1710000000002", "result"]
                  comparison_operator: "not empty"
                  value: ""
      - id: "1710000000004"
        position:
          x: 840
          y: 120
        data:
          type: llm
          title: "Synthesize Briefing"
          model:
            provider: openai
            name: gpt-4o
          prompt_template:
            - role: system
              text: |
                Summarize evidence for {{#1710000000001.query#}}:
                {{#1710000000002.result#}}
      - id: "1710000000005"
        position:
          x: 1100
          y: 120
        data:
          type: iteration
          title: "Process Followups"
          iterator_selector: ["1710000000001", "items"]
          is_parallel: true
          parallel_nums: 3
      - id: "1710000000099"
        parentId: "1710000000005"
        data:
          type: tool
          title: "MCP Lookup"
          provider_type: mcp
          provider_name: docs
          tool_name: lookup
          apiKey: "tok-nested-dify-secret"
      - id: "1710000000006"
        position:
          x: 1340
          y: 120
        data:
          type: human-input
          title: "Reviewer Approval"
          instructions: "Verify {{#1710000000004.text#}} before publishing."
      - id: "1710000000007"
        position:
          x: 1600
          y: 200
        data:
          type: end
          title: "Complete"
          outputs:
            - variable: finalBriefing
              value_selector: ["1710000000004", "text"]
    edges:
      - source: "1710000000001"
        target: "1710000000002"
      - source: "1710000000002"
        target: "1710000000003"
      - source: "1710000000003"
        sourceHandle: "has_hits"
        target: "1710000000004"
      - source: "1710000000003"
        sourceHandle: "false"
        target: "1710000000007"
      - source: "1710000000004"
        target: "1710000000005"
      - source: "1710000000005"
        target: "1710000000006"
      - source: "1710000000006"
        target: "1710000000007"
`
	raw1, err := exchangeAction(t, convertAction, map[string]any{
		"sourceFormat": "dify",
		"content":      difyYAML,
	})
	if err != nil {
		t.Fatalf("dify conversion failed: %v", err)
	}
	raw2, err := exchangeAction(t, convertAction, map[string]any{
		"sourceFormat": "dify",
		"content":      difyYAML,
	})
	if err != nil || string(raw1) != string(raw2) {
		t.Fatalf("non-deterministic dify output")
	}

	var out convertWorkflowOutput
	if err := sdk.DecodeStrictWithLimit(raw1, &out, maxConverterFrameBytes); err != nil {
		t.Fatal(err)
	}
	if out.TargetSchemaVersion != "workflow/2" || !out.Summary.PublishBlocked || out.Summary.UnsupportedCount != 0 {
		t.Fatalf("unexpected dify conversion summary: %+v", out.Summary)
	}
	if w := requireMigrationWarning(t, out, "ACTION_BINDING_REQUIRED", "1710000000005"); !strings.Contains(w.Message, "foreach.call") || !strings.Contains(w.Message, "mcp.tool") || !strings.Contains(w.Message, "lookup") {
		t.Fatalf("missing nested MCP binding information: %+v", w)
	}
	if strings.Contains(out.WorkflowJSON, "studio.") {
		t.Fatalf("retired studio.* target leaked into workflowJson: %s", out.WorkflowJSON)
	}
	if strings.Contains(out.WorkflowJSON, "sk-live-dify-secret-999") || strings.Contains(out.WorkflowJSON, "tok-nested-dify-secret") {
		t.Fatalf("secret leaked into workflowJson")
	}
	if out.Summary.StrippedCredentialCount < 2 {
		t.Fatalf("expected >=2 stripped credentials, got %v", out.StrippedCredentialPaths)
	}

	var def WFDefinition
	if err := json.Unmarshal([]byte(out.WorkflowJSON), &def); err != nil {
		t.Fatal(err)
	}
	if err := dsl.ValidateWorkflow2(def); err != nil {
		t.Fatalf("converted Dify workflow failed workflow/2 validation: %v\n%s", err, out.WorkflowJSON)
	}

	kinds := map[string]int{}
	caps := map[string]int{}
	for _, n := range def.Nodes {
		kinds[n.Kind]++
		if n.Call != nil {
			caps[n.Call.Capability]++
		}
		if n.Foreach != nil {
			caps[n.Foreach.Call.Capability]++
		}
	}
	for _, wantKind := range []string{"start", "call", "branch", "foreach", "approval", "end"} {
		if kinds[wantKind] == 0 {
			t.Fatalf("expected kind %q in converted Dify workflow, got %+v", wantKind, kinds)
		}
	}
	for _, wantCap := range []string{"knowledge.retrieval", "agent.run", "mcp.tool"} {
		if caps[wantCap] == 0 {
			t.Fatalf("expected capability %q in converted Dify workflow, got %+v", wantCap, caps)
		}
	}
}

func TestConvertRealN8nWorkflowWithParallelFanOutAndUnsupportedWarnings(t *testing.T) {
	manifest := loadManifestForTest(t)
	convertAction := actionByID(t, manifest, "dsl.convert-workflow")

	n8nJSON := `{
		"name": "Support Escalation Pipeline",
		"nodes": [
			{
				"id": "1",
				"name": "Webhook Trigger",
				"type": "n8n-nodes-base.webhook",
				"position": [100, 300],
				"parameters": {"path": "support-hook", "httpMethod": "POST"},
				"credentials": {"httpHeaderAuth": {"id": "c-1", "name": "Prod Header Key"}}
			},
			{
				"id": "note-1",
				"name": "Docs Sticky",
				"type": "n8n-nodes-base.stickyNote",
				"position": [100, 80],
				"parameters": {"content": "Internal notes"}
			},
			{
				"id": "2",
				"name": "Search KB",
				"type": "@n8n/n8n-nodes-langchain.vectorStoreInMemory",
				"position": [360, 180],
				"parameters": {"query": "={{ $json.topic }}", "topK": 5}
			},
			{
				"id": "3",
				"name": "Lookup CRM",
				"type": "n8n-nodes-base.httpRequest",
				"position": [360, 420],
				"parameters": {"url": "https://crm.example.com/api/customer", "method": "GET", "authorization": "Bearer sk-n8n-leak"}
			},
			{
				"id": "4",
				"name": "Draft Response",
				"type": "@n8n/n8n-nodes-langchain.agent",
				"position": [640, 300],
				"parameters": {"text": "Draft reply using {{ $node[\"Search KB\"].json.summary }}"}
			},
			{
				"id": "5",
				"name": "Legacy Shell Check",
				"type": "n8n-nodes-base.executeCommand",
				"position": [900, 300],
				"parameters": {"command": "echo unsafe"}
			},
			{
				"id": "6",
				"name": "Notify Feishu",
				"type": "n8n-nodes-base.feishu",
				"position": [1160, 300],
				"parameters": {"text": "Escalation ready"}
			}
		],
		"connections": {
			"Webhook Trigger": {
				"main": [[
					{"node": "Search KB", "type": "main", "index": 0},
					{"node": "Lookup CRM", "type": "main", "index": 0}
				]]
			},
			"Search KB": {
				"main": [[{"node": "Draft Response", "type": "main", "index": 0}]]
			},
			"Lookup CRM": {
				"main": [[{"node": "Draft Response", "type": "main", "index": 0}]]
			},
			"Draft Response": {
				"main": [[{"node": "Legacy Shell Check", "type": "main", "index": 0}]]
			},
			"Legacy Shell Check": {
				"main": [[{"node": "Notify Feishu", "type": "main", "index": 0}]]
			}
		}
	}`

	raw, err := exchangeAction(t, convertAction, map[string]any{
		"sourceFormat": "n8n",
		"content":      n8nJSON,
	})
	if err != nil {
		t.Fatalf("n8n conversion failed: %v", err)
	}
	var out convertWorkflowOutput
	if err := sdk.DecodeStrictWithLimit(raw, &out, maxConverterFrameBytes); err != nil {
		t.Fatal(err)
	}
	if out.TargetSchemaVersion != "workflow/2" {
		t.Fatalf("expected workflow/2, got %q", out.TargetSchemaVersion)
	}
	if out.Summary.ParallelGroupCount != 1 {
		t.Fatalf("expected 1 folded parallel fan-out group, got %+v", out.Summary)
	}
	if w := requireMigrationWarning(t, out, "ACTION_BINDING_REQUIRED", "3"); !strings.Contains(w.Message, "parallel.branches[lookup_crm]") || !strings.Contains(w.Message, "http.governed-request") {
		t.Fatalf("missing folded HTTP binding information: %+v", w)
	}
	if out.Summary.UnsupportedCount != 1 || !out.Summary.PublishBlocked || len(out.UnsupportedNodes) != 1 {
		t.Fatalf("expected 1 unsupported executeCommand node blocking publish, got %+v / %+v", out.Summary, out.UnsupportedNodes)
	}
	if out.UnsupportedNodes[0].SourceType != "n8n-nodes-base.executeCommand" || out.UnsupportedNodes[0].Remediation == "" {
		t.Fatalf("unexpected unsupported node report: %+v", out.UnsupportedNodes[0])
	}
	if strings.Contains(out.WorkflowJSON, "sk-n8n-leak") || strings.Contains(out.WorkflowJSON, "studio.") {
		t.Fatalf("secret or retired studio.* leaked into n8n workflowJson: %s", out.WorkflowJSON)
	}

	var def WFDefinition
	if err := json.Unmarshal([]byte(out.WorkflowJSON), &def); err != nil {
		t.Fatal(err)
	}
	if err := dsl.ValidateWorkflow2(def); err != nil {
		t.Fatalf("converted n8n workflow failed workflow/2 validation: %v\n%s", err, out.WorkflowJSON)
	}

	foundParallel := false
	for _, n := range def.Nodes {
		if n.Kind == "parallel" && n.Parallel != nil && len(n.Parallel.Branches) == 2 {
			foundParallel = true
		}
	}
	if !foundParallel {
		t.Fatalf("expected parallel node with 2 branches in converted n8n workflow: %s", out.WorkflowJSON)
	}

	// strictUnsupported=true must fail closed with sdk.ErrRejected when unsupported nodes exist.
	if _, err := exchangeAction(t, convertAction, map[string]any{
		"sourceFormat": "n8n",
		"content":      n8nJSON,
		"options":      map[string]any{"strictUnsupported": true},
	}); !errors.Is(err, sdk.ErrRejected) {
		t.Fatalf("expected strictUnsupported to reject workflow with executeCommand, got %v", err)
	}
}

func TestConvertWorkflowRejectsCyclesDanglingEdgesAndBadFormats(t *testing.T) {
	manifest := loadManifestForTest(t)
	convertAction := actionByID(t, manifest, "dsl.convert-workflow")

	// 1. Real Dify cycle (A -> B -> A) MUST fail closed!
	difyCycle := `{
		"app": {"name": "Cycle Flow"},
		"workflow": {
			"graph": {
				"nodes": [
					{"id": "n1", "data": {"type": "start", "title": "Start"}},
					{"id": "n2", "data": {"type": "llm", "title": "Step A"}},
					{"id": "n3", "data": {"type": "llm", "title": "Step B"}}
				],
				"edges": [
					{"source": "n1", "target": "n2"},
					{"source": "n2", "target": "n3"},
					{"source": "n3", "target": "n2"}
				]
			}
		}
	}`
	if _, err := exchangeAction(t, convertAction, map[string]any{
		"sourceFormat": "dify",
		"content":      difyCycle,
	}); !errors.Is(err, sdk.ErrRejected) {
		t.Fatalf("expected Dify cycle to be rejected, got %v", err)
	}

	// 2. Real n8n cycle MUST fail closed!
	n8nCycle := `{
		"name": "Cyclic n8n",
		"nodes": [
			{"id": "1", "name": "Start", "type": "n8n-nodes-base.manualTrigger", "parameters": {}},
			{"id": "2", "name": "NodeA", "type": "n8n-nodes-base.set", "parameters": {}},
			{"id": "3", "name": "NodeB", "type": "n8n-nodes-base.set", "parameters": {}}
		],
		"connections": {
			"Start": {"main": [[{"node": "NodeA", "type": "main", "index": 0}]]},
			"NodeA": {"main": [[{"node": "NodeB", "type": "main", "index": 0}]]},
			"NodeB": {"main": [[{"node": "NodeA", "type": "main", "index": 0}]]}
		}
	}`
	if _, err := exchangeAction(t, convertAction, map[string]any{
		"sourceFormat": "n8n",
		"content":      n8nCycle,
	}); !errors.Is(err, sdk.ErrRejected) {
		t.Fatalf("expected n8n cycle to be rejected, got %v", err)
	}

	// 3. Dangling target edge in n8n MUST fail closed!
	n8nDangling := `{
		"name": "Dangling n8n",
		"nodes": [
			{"id": "1", "name": "Start", "type": "n8n-nodes-base.manualTrigger", "parameters": {}}
		],
		"connections": {
			"Start": {"main": [[{"node": "MissingNode", "type": "main", "index": 0}]]}
		}
	}`
	if _, err := exchangeAction(t, convertAction, map[string]any{
		"sourceFormat": "n8n",
		"content":      n8nDangling,
	}); !errors.Is(err, sdk.ErrRejected) {
		t.Fatalf("expected n8n dangling edge to be rejected, got %v", err)
	}

	// 4. Unsupported sourceFormat fails closed!
	if _, err := exchangeAction(t, convertAction, map[string]any{
		"sourceFormat": "unknown-vendor",
		"content":      `{}`,
	}); !errors.Is(err, sdk.ErrRejected) {
		t.Fatalf("expected unknown sourceFormat to be rejected, got %v", err)
	}
}

func TestDifyCodeNodeProducesUnsupportedWarningAndValidDraft(t *testing.T) {
	manifest := loadManifestForTest(t)
	convertAction := actionByID(t, manifest, "dsl.convert-workflow")

	difyWithCode := `{
		"app": {"name": "Dify Inline Code Flow"},
		"workflow": {
			"graph": {
				"nodes": [
					{"id": "1", "data": {"type": "start", "title": "Start"}},
					{"id": "2", "data": {"type": "code", "title": "Python Transform", "code": "return {'x': 1}"}},
					{"id": "3", "data": {"type": "end", "title": "End"}}
				],
				"edges": [
					{"source": "1", "target": "2"},
					{"source": "2", "target": "3"}
				]
			}
		}
	}`
	raw, err := exchangeAction(t, convertAction, map[string]any{
		"sourceFormat": "dify",
		"content":      difyWithCode,
	})
	if err != nil {
		t.Fatalf("dify code conversion failed: %v", err)
	}
	var out convertWorkflowOutput
	if err := sdk.DecodeStrictWithLimit(raw, &out, maxConverterFrameBytes); err != nil {
		t.Fatal(err)
	}
	if !out.Summary.PublishBlocked || out.Summary.UnsupportedCount != 1 || len(out.UnsupportedNodes) != 1 || out.UnsupportedNodes[0].SourceType != "code" {
		t.Fatalf("expected publishBlocked=true with 1 unsupported code node, got %+v / %+v", out.Summary, out.UnsupportedNodes)
	}
	var def WFDefinition
	if err := json.Unmarshal([]byte(out.WorkflowJSON), &def); err != nil {
		t.Fatal(err)
	}
	if err := dsl.ValidateWorkflow2(def); err != nil {
		t.Fatalf("converted draft with code placeholder failed workflow/2 validation: %v", err)
	}
}

func TestTemplateMergePreviewCleanConflictAndForbiddenStripping(t *testing.T) {
	manifest := loadManifestForTest(t)
	mergeAction := actionByID(t, manifest, "template.merge.preview")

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

	raw, err := exchangeAction(t, mergeAction, map[string]any{
		"baseJson":     base,
		"localJson":    local,
		"upstreamJson": upstream,
	})
	if err != nil {
		t.Fatalf("template.merge.preview failed: %v", err)
	}
	var out templateMergeOutput
	if err := sdk.DecodeStrictWithLimit(raw, &out, maxConverterFrameBytes); err != nil {
		t.Fatal(err)
	}
	if out.HasConflicts || out.ApplyBlocked || out.ConflictCount != 0 || out.StrippedFieldCount != 6 {
		t.Fatalf("unexpected merge output: %+v", out)
	}
	for _, forbidden := range []string{"ws-base-leak", "sk-local-leak", "epoch-local-leak", "run-999", "whsec-upstream-leak"} {
		if strings.Contains(out.MergedJSON, forbidden) {
			t.Fatalf("forbidden value %q leaked into mergedJson", forbidden)
		}
	}

	rawC, err := exchangeAction(t, mergeAction, map[string]any{
		"baseJson":     `{"routing":{"timeoutSec":30},"title":"Base Title"}`,
		"localJson":    `{"routing":{"timeoutSec":90},"title":"Local Title"}`,
		"upstreamJson": `{"routing":{"timeoutSec":45},"title":"Upstream Title"}`,
	})
	if err != nil {
		t.Fatalf("conflict merge failed: %v", err)
	}
	var outC templateMergeOutput
	if err := sdk.DecodeStrictWithLimit(rawC, &outC, maxConverterFrameBytes); err != nil {
		t.Fatal(err)
	}
	if !outC.HasConflicts || !outC.ApplyBlocked || outC.ConflictCount != 2 {
		t.Fatalf("expected 2 conflicts + applyBlocked=true, got %+v", outC)
	}
}
