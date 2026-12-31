package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/dsl"
)

const difySplit = `{"workflow":{"graph":{"nodes":[
  {"id":"s","data":{"type":"start","variables":[{"variable":"a"},{"variable":"b"}]}},
  {"id":"test","data":{"type":"if-else","cases":[{"case_id":"ok","logical_operator":"and","conditions":[
    {"variable_selector":["s","a"],"comparison_operator":"is","value":"yes"},
    {"variable_selector":["s","b"],"comparison_operator":"is","value":"yes"}]}]}},
  {"id":"y","data":{"type":"end","title":"Accept"}},
  {"id":"n","data":{"type":"end","title":"Reject"}}],
  "edges":[{"source":"s","target":"test"},{"source":"test","sourceHandle":"ok","target":"y"},{"source":"test","sourceHandle":"false","target":"n"}]}}}`

const n8nSplit = `{"nodes":[
  {"name":"Entry","type":"n8n-nodes-base.webhook"},
  {"id":"test","name":"Gate","type":"n8n-nodes-base.if","parameters":{"conditions":{"combinator":"and","conditions":[
    {"leftValue":"={{ $json.a }}","operator":{"operation":"equals"},"rightValue":"yes"},
    {"leftValue":"={{ $json.b }}","operator":{"operation":"equals"},"rightValue":"yes"}]}}},
  {"name":"Accept","type":"n8n-nodes-base.respondToWebhook"},
  {"name":"Reject","type":"n8n-nodes-base.respondToWebhook"}],
  "connections":{"Entry":{"main":[[{"node":"Gate"}]]},"Gate":{"main":[[{"node":"Accept"}],[{"node":"Reject"}]]}}}`

func convertDraft(t *testing.T, format, content string) convertWorkflowOutput {
	t.Helper()
	action := actionByID(t, loadManifestForTest(t), "dsl.convert-workflow")
	raw, err := exchangeAction(t, action, map[string]any{"sourceFormat": format, "content": content})
	if err != nil {
		t.Fatalf("conversion rejected: %v", err)
	}
	var out convertWorkflowOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Follow only the emitted start, equality branches and end nodes, independently
// of the converter. A branch count alone cannot detect incorrectly wired edges.
func splitOutcome(t *testing.T, out convertWorkflowOutput, a, b bool) string {
	t.Helper()
	var def WFDefinition
	if err := json.Unmarshal([]byte(out.WorkflowJSON), &def); err != nil {
		t.Fatal(err)
	}
	if err := dsl.ValidateWorkflow2(def); err != nil {
		t.Fatal(err)
	}
	nodes := map[string]WFNode{}
	for _, node := range def.Nodes {
		nodes[node.ID] = node
	}
	input := "{{input."
	if out.SourceFormat == "n8n" {
		input = "{{input.payload."
	}
	values := map[any]bool{input + "a}}": a, input + "b}}": b}
	current := ""
	for _, edge := range def.Edges {
		if edge.From == "start" {
			current = edge.To
		}
	}
	for range len(nodes) {
		node := nodes[current]
		if node.Kind == "end" {
			return node.Label
		}
		if node.Branch == nil {
			t.Fatalf("expected branch at %s", current)
		}
		current = node.Branch.DefaultTargetNodeID
		for _, r := range node.Branch.Rules {
			value, ok := values[r.Condition.Left]
			if !ok || r.Condition.Op != "eq" || r.Condition.Right != "yes" {
				t.Fatalf("incorrect condition %+v", r.Condition)
			}
			if value {
				current = r.TargetNodeID
				break
			}
		}
	}
	t.Fatal("no terminal node")
	return ""
}

func TestCompoundConditionRoutes(t *testing.T) {
	for format, source := range map[string]string{"dify": difySplit, "n8n": n8nSplit} {
		for _, join := range []string{"and", "or"} {
			t.Run(format+"/"+join, func(t *testing.T) {
				content := strings.Replace(source, `"and"`, fmt.Sprintf("%q", join), 1)
				out := convertDraft(t, format, content)
				if out.Summary.PublishBlocked {
					t.Fatalf("supported condition blocked: %+v", out.Warnings)
				}
				for _, a := range []bool{false, true} {
					for _, b := range []bool{false, true} {
						want := "Reject"
						if (join == "and" && a && b) || (join == "or" && (a || b)) {
							want = "Accept"
						}
						if got := splitOutcome(t, out, a, b); got != want {
							t.Fatalf("a=%v %s b=%v routed to %s, want %s", a, join, b, got, want)
						}
					}
				}
			})
		}
	}
}

func TestUnrepresentableConditionsBlockPublication(t *testing.T) {
	for _, tc := range []struct{ format, source, find, replace string }{
		{"dify", difySplit, `"and"`, `"xor"`},
		{"dify", difySplit, `"is"`, `"regex"`},
		{"dify", difySplit, `["s","b"]`, `["missing","b"]`},
		{"dify", difySplit, `["s","b"]`, `["y","b"]`},
		{"dify", difySplit, `"sourceHandle":"false"`, `"sourceHandle":"other"`},
		{"n8n", n8nSplit, `"equals"`, `"regex"`},
		{"n8n", n8nSplit, `$json.b`, `$json.b.toUpperCase()`},
		{"n8n", n8nSplit, `"and"`, `"xor"`},
		{"n8n", n8nSplit, `"combinator":"and"`, `"combinator":"or","options":{"caseSensitive":false}`},
		{"n8n", n8nSplit, `n8n-nodes-base.webhook`, `n8n-nodes-base.manualTrigger`},
	} {
		t.Run(tc.format+"/"+tc.replace, func(t *testing.T) {
			source := strings.Replace(tc.source, tc.find, tc.replace, 1)
			out := convertDraft(t, tc.format, source)
			if !out.Summary.PublishBlocked || len(out.UnsupportedNodes) != 1 || out.UnsupportedNodes[0].SourceNodeID != "test" {
				t.Fatalf("invalid predicate silently converted: %+v", out.Summary)
			}
			if out.WorkflowJSON != "" || out.WorkflowDigest != "" || out.Summary.EmittedNodeCount != 0 {
				t.Fatal("unsafe predicate must not emit an executable definition")
			}
			requireMigrationWarning(t, out, "UNSUPPORTED_CONDITION", "test")
			requireStrictRejection(t, tc.format, source)
		})
	}
}

func TestSwitchFallthroughAndFirstMatch(t *testing.T) {
	const source = `{"nodes":[
		{"name":"Entry","type":"n8n-nodes-base.webhook"},
		{"name":"Switch","type":"n8n-nodes-base.switch","parameters":{"rules":{"values":[
			{"conditions":{"combinator":"and","conditions":[
				{"leftValue":"={{ $json.a }}","operator":{"operation":"equals"},"rightValue":"yes"},
				{"leftValue":"={{ $json.b }}","operator":{"operation":"equals"},"rightValue":"yes"}]}},
			{"conditions":{"conditions":[{"leftValue":"={{ $json.a }}","operator":{"operation":"equals"},"rightValue":"yes"}]}}
		]}}},
		{"name":"Accept","type":"n8n-nodes-base.respondToWebhook"},
		{"name":"Review","type":"n8n-nodes-base.respondToWebhook"},
		{"name":"Reject","type":"n8n-nodes-base.respondToWebhook"}],
		"connections":{"Entry":{"main":[[{"node":"Switch"}]]},"Switch":{"main":[[{"node":"Accept"}],[{"node":"Review"}],[{"node":"Reject"}]]}}}`
	out := convertDraft(t, "n8n", source)
	for _, tc := range []struct {
		a, b bool
		want string
	}{{true, true, "Accept"}, {true, false, "Review"}, {false, true, "Reject"}} {
		if got := splitOutcome(t, out, tc.a, tc.b); got != tc.want {
			t.Fatalf("switch(%v,%v)=%s, want %s", tc.a, tc.b, got, tc.want)
		}
	}
}

func requireMigrationWarning(t *testing.T, out convertWorkflowOutput, code, sourceID string) conversionWarning {
	t.Helper()
	for _, w := range out.Warnings {
		if w.Code == code && w.SourceNodeID == sourceID && w.Remediation != "" {
			return w
		}
	}
	t.Fatalf("missing %s remediation for %s", code, sourceID)
	return conversionWarning{}
}

func requireStrictRejection(t *testing.T, format, content string) {
	t.Helper()
	action := actionByID(t, loadManifestForTest(t), "dsl.convert-workflow")
	_, err := exchangeAction(t, action, map[string]any{"sourceFormat": format, "content": content, "options": map[string]bool{"strictUnsupported": true}})
	if !errors.Is(err, sdk.ErrRejected) {
		t.Fatalf("strict conversion must reject unsafe migration, got %v", err)
	}
}

func TestUnboundActionsBlockPublication(t *testing.T) {
	for typ, action := range map[string]string{"set": "tool.set", "httpRequest": "http.governed-request", "splitInBatches": "batch.process-item"} {
		t.Run(typ, func(t *testing.T) {
			content := fmt.Sprintf(`{"nodes":[{"name":"Entry","type":"n8n-nodes-base.webhook"},{"id":"orig","name":"Lookup","type":"n8n-nodes-base.%s"}],"connections":{"Entry":{"main":[[{"node":"Lookup"}]]}}}`, typ)
			out := convertDraft(t, "n8n", content)
			if !out.Summary.PublishBlocked {
				t.Fatalf("unbound %s allowed publication", action)
			}
			w := requireMigrationWarning(t, out, "ACTION_BINDING_REQUIRED", "orig")
			if !strings.Contains(w.Message, action) || !strings.Contains(w.Message, "tool.v2") || !strings.Contains(out.WorkflowJSON, action) {
				t.Fatalf("missing editable action mapping for %s", action)
			}
			requireStrictRejection(t, "n8n", content)
		})
	}
}
