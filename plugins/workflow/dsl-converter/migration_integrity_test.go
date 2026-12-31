package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestDifyRetrievalInputsUseStructuredHitsAndTextSummary(t *testing.T) {
	const source = `{"nodes":[
		{"id":"s","data":{"type":"start","variables":[{"variable":"query"}]}},
		{"id":"r","data":{"type":"knowledge-retrieval","title":"lookup","query_variable_selector":["s","query"]}},
		{"id":"gate","data":{"type":"if-else","conditions":[{"variable_selector":["r","result"],"comparison_operator":"not empty"}]}},
		{"id":"answer","data":{"type":"llm","prompt_template":[{"role":"user","text":"Summarize {{#r.result#}}"}]}},
		{"id":"end","data":{"type":"end","outputs":[{"variable":"sources","value_selector":["r","result"]}]}}],
		"edges":[{"source":"s","target":"r"},{"source":"r","target":"gate"},
			{"source":"gate","sourceHandle":"true","target":"answer"},{"source":"gate","sourceHandle":"false","target":"end"},{"source":"answer","target":"end"}]}`
	out := convertDraft(t, "dify", source)
	if out.Summary.PublishBlocked || strings.Contains(out.WorkflowJSON, "lookup.result") ||
		strings.Count(out.WorkflowJSON, "{{lookup.hits}}") != 2 || !strings.Contains(out.WorkflowJSON, "{{lookup.summary}}") {
		t.Fatal("retrieval branch and result require hits, prompt requires summary")
	}
}

func TestIncompleteRoutingCannotPublish(t *testing.T) {
	for _, tc := range []struct{ name, format, content, code, source string }{
		{"unknown-input", "dify", strings.Replace(difySplit, `["s","b"]`, `["s","missing"]`, 1), "UNSUPPORTED_CONDITION", "test"},
		{"classifier", "dify", `{"nodes":[{"id":"s","data":{"type":"start"}},{"id":"q","data":{"type":"question-classifier","classes":[{"id":"a","name":"A"},{"id":"b","name":"B"}]}},{"id":"a","data":{"type":"end"}},{"id":"b","data":{"type":"end"}}],"edges":[{"source":"s","target":"q"},{"source":"q","sourceHandle":"a","target":"a"},{"source":"q","sourceHandle":"b","target":"b"}]}`, "CLASSIFIER_MAPPING_REQUIRED", "q"},
		{"fanout", "dify", `{"nodes":[{"id":"s","data":{"type":"start"}},{"id":"a","data":{"type":"end"}},{"id":"b","data":{"type":"end"}}],"edges":[{"source":"s","target":"a"},{"source":"s","target":"b"}]}`, "UNSUPPORTED_FAN_OUT", "s"},
		{"pruned", "dify", `{"nodes":[{"id":"s","data":{"type":"start"}},{"id":"a","data":{"type":"end"}},{"id":"b","data":{"type":"end"}}],"edges":[{"source":"s","target":"a"}]}`, "UNREACHABLE_NODE", "b"},
		{"processed-item", "n8n", `{"nodes":[{"name":"Hook","type":"n8n-nodes-base.webhook"},{"name":"Work","type":"n8n-nodes-base.set"},{"name":"Return","type":"n8n-nodes-base.respondToWebhook","parameters":{"responseBody":"={{ $json.message }}"}}],"connections":{"Hook":{"main":[[{"node":"Work"}]]},"Work":{"main":[[{"node":"Return"}]]}}}`, "UNSUPPORTED_EXPRESSION", "Return"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := convertDraft(t, tc.format, tc.content)
			if !out.Summary.PublishBlocked || out.WorkflowJSON != "" || out.WorkflowDigest != "" || out.Summary.EmittedNodeCount != 0 {
				t.Fatal("lossy routing produced a runnable definition")
			}
			requireMigrationWarning(t, out, tc.code, tc.source)
			requireStrictRejection(t, tc.format, tc.content)
		})
	}
}

func TestWebhookCurrentItemAndExplicitRefs(t *testing.T) {
	for _, tc := range []struct{ expression, want string }{
		{"={{ $json.message }}", "{{input.payload.message}}"},
		{`={{ $node["Hook"].json.message }}`, "{{input.payload.message}}"},
		{"={{ $json }}", "{{input.payload}}"},
		{`={{ $node["Hook"].json }}`, "{{input.payload}}"},
	} {
		s, _ := json.Marshal(tc.expression)
		content := fmt.Sprintf(`{"nodes":[{"name":"Hook","type":"n8n-nodes-base.webhook"},{"name":"Return","type":"n8n-nodes-base.respondToWebhook","parameters":{"responseBody":%s}}],"connections":{"Hook":{"main":[[{"node":"Return"}]]}}}`, s)
		out := convertDraft(t, "n8n", content)
		var def WFDefinition
		if out.Summary.PublishBlocked || json.Unmarshal([]byte(out.WorkflowJSON), &def) != nil {
			t.Fatalf("supported webhook reference %q blocked", tc.expression)
		}
		found := false
		for _, node := range def.Nodes {
			if node.Kind == "end" && node.End != nil && node.End.Outputs["response"] == tc.want {
				found = true
			}
		}
		if !found {
			t.Errorf("webhook expression %s not mapped to %s", tc.expression, tc.want)
		}
	}
}

func TestMigrationDropsEmbeddedCredentials(t *testing.T) {
	for _, tc := range []struct{ format, content string }{
		{"n8n", `{"nodes":[{"name":"Hook","type":"n8n-nodes-base.webhook"},{"name":"Request","type":"n8n-nodes-base.httpRequest","parameters":{"url":"https://example.invalid/lookup?api%5Fkey=canary-url","jsonHeaders":"{\"Authorization\":\"Bearer canary-header\"}"}}],"connections":{"Hook":{"main":[[{"node":"Request"}]]}}}`},
		{"dify", `{"nodes":[{"id":"s","data":{"type":"start"}},{"id":"h","data":{"type":"http-request","url":"https://u:canary-auth@example.invalid/a?token=canary-param"}},{"id":"e","data":{"type":"end"}}],"edges":[{"source":"s","target":"h"},{"source":"h","target":"e"}]}`},
	} {
		t.Run(tc.format, func(t *testing.T) {
			out := convertDraft(t, tc.format, tc.content)
			raw, _ := json.Marshal(out)
			if strings.Contains(string(raw), "canary-") || out.Summary.StrippedCredentialCount == 0 || !out.Summary.PublishBlocked {
				t.Fatal("embedded credential survived conversion or stripping went unreported")
			}
		})
	}
}
func TestMergeRemovesConnectionRefs(t *testing.T) {
	action := actionByID(t, loadManifestForTest(t), "template.merge.preview")
	raw, err := exchangeAction(t, action, map[string]any{
		"baseJson":     `{"base":{"connectionRef":"canary-base"}}`,
		"localJson":    `{"nodes":[{"call":{"inputs":{"connectionRef":"canary-local"}}}]}`,
		"upstreamJson": `{"up":{"connection_ref":"canary-upstream","url":"https://example.invalid?q=ok&token=canary-token"}}`,
	})
	var out templateMergeOutput
	if err != nil || json.Unmarshal(raw, &out) != nil || out.StrippedFieldCount != 4 || strings.Contains(string(raw), "canary-") {
		t.Fatal("workspace-specific connection transferred during merge")
	}
}
