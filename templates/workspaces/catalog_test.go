package workspaces

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestFrozenTemplateCatalogAndDigests(t *testing.T) {
	idx, defs, err := LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog failed: %v", err)
	}
	if len(idx.Templates) != len(defs) {
		t.Fatalf("catalog has %d entries but loaded %d definitions", len(idx.Templates), len(defs))
	}
	// These pre-release baselines are independent of index.json. The canonical
	// digest includes provider, contract and requires, even for valid DAG edits.
	// Additional templates and revisions are checked by LoadCatalog above.
	frozen := map[string]struct {
		id         string
		version    string
		digest     string
		title      string
		minEntries int
	}{
		"ai-development-space.v1": {
			id:         "430a52a8-e973-4822-a8ff-a40578cd3501",
			version:    "1",
			digest:     "b74d0e82fbb8b469a98e0fd460b4e460eaaba61cf397abbe362a44e6a6a56790",
			title:      "AI Development Space（AI 开发空间）",
			minEntries: 7,
		},
	}
	for i, item := range idx.Templates {
		want, ok := frozen[item.Key]
		if !ok {
			continue
		}
		delete(frozen, item.Key)
		def := defs[i]
		if def.ID != want.id || def.Version != want.version {
			t.Fatalf("template %s identity %s@%s, want %s@%s", item.Key, def.ID, def.Version, want.id, want.version)
		}
		if def.Title != want.title {
			t.Fatalf("template %s title=%q want %q", item.Key, def.Title, want.title)
		}
		if len(def.Entries) < want.minEntries {
			t.Fatalf("template %s entries=%d want >= %d", item.Key, len(def.Entries), want.minEntries)
		}
		digest, err := def.ContentDigest()
		if err != nil || digest != want.digest {
			t.Fatalf("template %s digest %q, want %q (error %v)", item.Key, digest, want.digest, err)
		}
	}
	for key := range frozen {
		t.Errorf("missing frozen template %s", key)
	}
}

func TestDevelopmentSpaceHasIndependentOptionalEntries(t *testing.T) {
	raw, err := Assets.ReadFile("ai-development-space.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	d, err := ParseDefinition("ai-development-space.v1.json", raw)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		id, provider, contract string
		requires               []string
	}{
		{"knowledge", "host.knowledge.library", "knowledge.library.v1", []string{}},
		{"review", "host.workflow.orchestrator", "workflow.development-review.v1", []string{"knowledge"}},
		{"mcp", "host.mcp.server", "mcp.server.readonly.v1", []string{"knowledge"}},
		{"quota", "host.ai.quota", "governance.ai-quota.v1", []string{}},
		{"trace", "host.agent.trace", "observability.agent-trace.v1", []string{}},
		{"approval", "host.workflow.orchestrator", "workflow.approval.v2", []string{"review"}},
		{"application", "host.declarative.apps", "business.application.v1", []string{}},
	}
	if len(d.Entries) != len(want) {
		t.Fatalf("unexpected entry count: %d", len(d.Entries))
	}
	for i, w := range want {
		e := d.Entries[i]
		if e.ID != w.id || e.Provider != w.provider || e.Contract != w.contract ||
			!slices.Equal(e.Requires, w.requires) || e.Workflow != nil {
			t.Fatalf("unexpected entry for %q", w.id)
		}
	}
	// Each optional feature may be omitted independently, without adding a
	// provider, plugin package, token or a workflow-specific payload.
	if err := ValidateEntries(d.Entries[6:]); err != nil {
		t.Fatal("the application module must be selectable on its own")
	}
	for mask := range 32 {
		core := d.Clone()
		core.Entries = core.Entries[:2]
		for i, item := range d.Entries[2:] {
			if mask&(1<<i) != 0 {
				core.Entries = append(core.Entries, item)
			}
		}
		if ValidateDefinition(core) != nil {
			t.Fatalf("optional entry mask %05b broke review", mask)
		}
	}
	if ValidateEntries(d.Entries[1:]) == nil {
		t.Fatal("review without its knowledge source must fail")
	}
}

func TestParseDefinitionRejectsSchemaAndGraphViolations(t *testing.T) {
	validBase := `{"key":"demo.v1","id":"02f12b64-bb94-40e4-8011-8b905ab01b71","version":"1","title":"示例","entries":[]}`
	if _, err := ParseDefinition("demo.v1.json", []byte(validBase)); err != nil {
		t.Fatalf("valid definition failed: %v", err)
	}

	cases := []struct {
		name     string
		filename string
		payload  string
	}{
		{
			name:     "unknown-field",
			filename: "demo.v1.json",
			payload:  `{"key":"demo.v1","id":"02f12b64-bb94-40e4-8011-8b905ab01b71","version":"1","title":"示例","purpose":"extra","entries":[]}`,
		},
		{
			name:     "duplicate-key",
			filename: "demo.v1.json",
			payload:  `{"key":"demo.v1","key":"demo.v1","id":"02f12b64-bb94-40e4-8011-8b905ab01b71","version":"1","title":"示例","entries":[]}`,
		},
		{
			name:     "filename-mismatch",
			filename: "other.v1.json",
			payload:  validBase,
		},
		{
			name:     "null-entries",
			filename: "demo.v1.json",
			payload:  `{"key":"demo.v1","id":"02f12b64-bb94-40e4-8011-8b905ab01b71","version":"1","title":"示例","entries":null}`,
		},
		{
			name:     "cycle-in-requires",
			filename: "demo.v1.json",
			payload:  `{"key":"demo.v1","id":"02f12b64-bb94-40e4-8011-8b905ab01b71","version":"1","title":"示例","entries":[{"id":"a","label":"A","provider":"local.a","contract":"c.v1","requires":["b"]},{"id":"b","label":"B","provider":"local.b","contract":"c.v1","requires":["a"]}]}`,
		},
		{
			name:     "dangling-requires",
			filename: "demo.v1.json",
			payload:  `{"key":"demo.v1","id":"02f12b64-bb94-40e4-8011-8b905ab01b71","version":"1","title":"示例","entries":[{"id":"a","label":"A","provider":"local.a","contract":"c.v1","requires":["missing"]}]}`,
		},
		{
			name:     "duplicate-requires",
			filename: "demo.v1.json",
			payload:  `{"key":"demo.v1","id":"02f12b64-bb94-40e4-8011-8b905ab01b71","version":"1","title":"示例","entries":[{"id":"a","label":"A","provider":"local.a","contract":"c.v1","requires":[]},{"id":"b","label":"B","provider":"local.b","contract":"c.v1","requires":["a","a"]}]}`,
		},
		{
			name:     "duplicate-entry-id",
			filename: "demo.v1.json",
			payload:  `{"key":"demo.v1","id":"02f12b64-bb94-40e4-8011-8b905ab01b71","version":"1","title":"示例","entries":[{"id":"a","label":"A","provider":"local.a","contract":"c.v1","requires":[]},{"id":"a","label":"B","provider":"local.b","contract":"c.v1","requires":[]}]}`,
		},
		{
			name:     "invalid-provider-regex",
			filename: "demo.v1.json",
			payload:  `{"key":"demo.v1","id":"02f12b64-bb94-40e4-8011-8b905ab01b71","version":"1","title":"示例","entries":[{"id":"a","label":"A","provider":"BAD_PROVIDER","contract":"c.v1","requires":[]}]}`,
		},
		{
			name:     "control-char-in-label",
			filename: "demo.v1.json",
			payload:  `{"key":"demo.v1","id":"02f12b64-bb94-40e4-8011-8b905ab01b71","version":"1","title":"示例","entries":[{"id":"a","label":"A\nB","provider":"local.a","contract":"c.v1","requires":[]}]}`,
		},
		{
			name:     "label-exceeds-80-runes",
			filename: "demo.v1.json",
			payload:  `{"key":"demo.v1","id":"02f12b64-bb94-40e4-8011-8b905ab01b71","version":"1","title":"示例","entries":[{"id":"a","label":"` + strings.Repeat("字", 81) + `","provider":"local.a","contract":"c.v1","requires":[]}]}`,
		},
		{
			name:     "invalid-workflow-steps",
			filename: "demo.v1.json",
			payload:  `{"key":"demo.v1","id":"02f12b64-bb94-40e4-8011-8b905ab01b71","version":"1","title":"示例","entries":[{"id":"knowledge","label":"检索","provider":"local.bm25","contract":"knowledge.sources.v1","requires":[]},{"id":"workflow","label":"流程","provider":"local.research","contract":"workflow.research.v1","requires":["knowledge"],"workflow":{"knowledgeProvider":"local.bm25","steps":["retrieve","unknown","extract"],"excerpts":2}}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseDefinition(tc.filename, []byte(tc.payload)); !errors.Is(err, ErrInvalidTemplate) {
				t.Fatalf("%s expected ErrInvalidTemplate, got %v", tc.name, err)
			}
		})
	}

	// Verify >64 entries rejected and >32 requires rejected.
	tooMany := make([]Entry, 65)
	for i := range tooMany {
		tooMany[i] = Entry{ID: fmt.Sprintf("e-%d", i), Label: "L", Provider: "local.p", Contract: "c.v1", Requires: []string{}}
	}
	if err := ValidateEntries(tooMany); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected >64 entries rejected, got %v", err)
	}

	manyDeps := make([]Entry, 34)
	reqs := make([]string, 33)
	for i := 0; i < 33; i++ {
		id := fmt.Sprintf("d-%d", i)
		manyDeps[i] = Entry{ID: id, Label: "D", Provider: "local.p", Contract: "c.v1", Requires: []string{}}
		reqs[i] = id
	}
	manyDeps[33] = Entry{ID: "sink", Label: "S", Provider: "local.p", Contract: "c.v1", Requires: reqs}
	if err := ValidateEntries(manyDeps); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected >32 requires rejected, got %v", err)
	}
}

func TestRichWorkspaceTemplatesAndBundleValidation(t *testing.T) {
	idx, defs, err := LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog failed: %v", err)
	}
	wantRich := map[string]string{
		"crm-sales-pipeline.v1": "75eef12be5790596b4502ae912a1c4cf461e885e9563cec60c126161baf5b329",
		"project-kanban-ops.v1": "0e315d3bf8627dffed3e6aad2f91f3ecb3db09b3daba220f192426e8369cc2d0",
	}
	for i, item := range idx.Templates {
		wantDigest, ok := wantRich[item.Key]
		if !ok {
			continue
		}
		delete(wantRich, item.Key)
		def := defs[i]
		if def.Bundle == nil || def.Bundle.Format != BundleFormat {
			t.Fatalf("rich template %s missing valid bundle", item.Key)
		}
		if len(def.Bundle.DeclarativeApps) != 1 || len(def.Bundle.Workflows) != 1 || len(def.Bundle.AgentRoles) != 1 || len(def.Bundle.RecommendedPlugins) != 2 {
			t.Fatalf("unexpected bundle counts for %s: %+v", item.Key, def.Bundle)
		}
		gotDigest, err := def.ContentDigest()
		if err != nil || gotDigest != wantDigest {
			t.Fatalf("rich template %s digest=%q want=%q err=%v", item.Key, gotDigest, wantDigest, err)
		}
	}
	for missing := range wantRich {
		t.Fatalf("missing rich template %s in catalog", missing)
	}

	// Verify enterprise-rag-ops.v1 zero-Host-change industry bundle (knowledge.provider + event trigger + approval).
	// Checked independently in TestEnterpriseRagOpsBlueprint below.

	// Negative validation: malformed bundle format, secret literal in instructions, disallowed tool, bad field kind.
	raw, err := Assets.ReadFile("crm-sales-pipeline.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	base, err := ParseDefinition("crm-sales-pipeline.v1.json", raw)
	if err != nil {
		t.Fatal(err)
	}
	badCases := []struct {
		name   string
		mutate func(*Definition)
	}{
		{"wrong-format", func(d *Definition) { d.Bundle.Format = "bad/1" }},
		{"secret-instructions", func(d *Definition) { d.Bundle.AgentRoles[0].Instructions = "Use Bearer abcdefgh1234567890" }},
		{"disallowed-tool", func(d *Definition) { d.Bundle.AgentRoles[0].AllowedTools = []string{"shell_exec"} }},
		{"unknown-field-kind", func(d *Definition) { d.Bundle.DeclarativeApps[0].Spec.Tables[0].Fields[0].Kind = "script" }},
		{"indexed-richtext", func(d *Definition) { d.Bundle.DeclarativeApps[0].Spec.Tables[0].Fields[5].Indexed = true }},
		{"bad-workflow-version", func(d *Definition) { d.Bundle.Workflows[0].Definition.SchemaVersion = "workflow/1" }},
		{"duplicate-plugin", func(d *Definition) {
			d.Bundle.RecommendedPlugins = append(d.Bundle.RecommendedPlugins, d.Bundle.RecommendedPlugins[0])
		}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			cand := base.Clone()
			tc.mutate(&cand)
			if err := ValidateDefinition(cand); !errors.Is(err, ErrInvalidTemplate) {
				t.Fatalf("%s: expected ErrInvalidTemplate, got %v", tc.name, err)
			}
		})
	}
}

func TestEnterpriseRagOpsBlueprint(t *testing.T) {
	raw, err := Assets.ReadFile("enterprise-rag-ops.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	def, err := ParseDefinition("enterprise-rag-ops.v1.json", raw)
	if err != nil {
		t.Fatalf("ParseDefinition(enterprise-rag-ops.v1.json) failed: %v", err)
	}
	digest, err := def.ContentDigest()
	if err != nil {
		t.Fatal(err)
	}
	if def.Bundle == nil || def.Bundle.Format != BundleFormat {
		t.Fatalf("enterprise-rag-ops.v1 missing valid aboard.workspace-bundle/1")
	}
	if len(def.Bundle.DeclarativeApps) != 1 || len(def.Bundle.Workflows) != 2 || len(def.Bundle.AgentRoles) != 1 || len(def.Bundle.RecommendedPlugins) != 4 {
		t.Fatalf("unexpected enterprise-rag-ops.v1 bundle counts: apps=%d wfs=%d roles=%d plugins=%d",
			len(def.Bundle.DeclarativeApps), len(def.Bundle.Workflows), len(def.Bundle.AgentRoles), len(def.Bundle.RecommendedPlugins))
	}
	if def.Bundle.Workflows[0].TriggerKind != "event" {
		t.Fatalf("expected event trigger on post_parse workflow, got %q", def.Bundle.Workflows[0].TriggerKind)
	}
	hasKPNode, hasApproval := false, false
	for _, wf := range def.Bundle.Workflows {
		for _, n := range wf.Definition.Nodes {
			if n.Call != nil && n.Call.Capability == "knowledge.provider" {
				if wf.Key == "post_parse_approval_flow" {
					hasKPNode = true
				}
				if !strings.Contains(n.Call.Action, ":") {
					t.Fatalf("workflow %s node %s action=%q must use <bindingId>:<operation>", wf.Key, n.ID, n.Call.Action)
				}
				ref, ok := n.Call.Inputs["connectionRef"].(string)
				if !ok || !connectionRefRe.MatchString(ref) || strings.Contains(ref, "{{") {
					t.Fatalf("workflow %s node %s requires literal vault connectionRef, got %#v", wf.Key, n.ID, n.Call.Inputs["connectionRef"])
				}
				for _, forbidden := range []string{"connection", "secrets", "bindingId"} {
					if _, exists := n.Call.Inputs[forbidden]; exists {
						t.Fatalf("workflow %s node %s must not set %q in inputs", wf.Key, n.ID, forbidden)
					}
				}
			}
			if wf.Key == "post_parse_approval_flow" && n.Kind == "approval" {
				hasApproval = true
			}
		}
	}
	if !hasKPNode || !hasApproval {
		t.Fatalf("post_parse workflow must contain both knowledge.provider call and approval gate (kp=%v approval=%v)", hasKPNode, hasApproval)
	}
	const wantDigest = "a4f8d87d74b458a5e2b6efa5a5c4376fc90631c66440393095933bee57797081"
	if digest != wantDigest {
		t.Fatalf("enterprise-rag-ops.v1 digest=%q want=%q", digest, wantDigest)
	}

	// Negative tests mirroring Host workflow.ValidateDefinition vault connectionRef guard.
	badConnCases := []struct {
		name   string
		mutate func(*Definition)
	}{
		{"missing-connectionRef", func(d *Definition) {
			delete(d.Bundle.Workflows[0].Definition.Nodes[1].Call.Inputs, "connectionRef")
		}},
		{"templated-connectionRef", func(d *Definition) {
			d.Bundle.Workflows[0].Definition.Nodes[1].Call.Inputs["connectionRef"] = "{{input.conn}}"
		}},
		{"inline-connection", func(d *Definition) {
			d.Bundle.Workflows[0].Definition.Nodes[1].Call.Inputs["connection"] = map[string]any{"baseUrl": "https://example.com"}
		}},
		{"inline-secrets", func(d *Definition) {
			d.Bundle.Workflows[0].Definition.Nodes[1].Call.Inputs["secrets"] = map[string]any{"apiKey": "raw"}
		}},
	}
	for _, tc := range badConnCases {
		t.Run(tc.name, func(t *testing.T) {
			cand := def.Clone()
			tc.mutate(&cand)
			if err := ValidateDefinition(cand); !errors.Is(err, ErrInvalidTemplate) {
				t.Fatalf("%s: expected ErrInvalidTemplate, got %v", tc.name, err)
			}
		})
	}
}

func TestExternalWorkflowHubBlueprint(t *testing.T) {
	raw, err := Assets.ReadFile("external-workflow-hub.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	def, err := ParseDefinition("external-workflow-hub.v1.json", raw)
	if err != nil {
		t.Fatalf("ParseDefinition(external-workflow-hub.v1.json) failed: %v", err)
	}
	digest, err := def.ContentDigest()
	if err != nil {
		t.Fatal(err)
	}
	const wantDigest = "88ae9f2652128683fa18e28aff40a20500a0779e1fc31205f3fa81ba60d11a53"
	if digest != wantDigest {
		t.Fatalf("external-workflow-hub.v1 digest=%q want=%q", digest, wantDigest)
	}

	// Verify optional workflow.provider slot coexists independently alongside host.workflow.orchestrator.
	hasOrchestrator, hasOptionalProvider := false, false
	var withoutOptional []Entry
	for _, e := range def.Entries {
		if e.ID == "workflow" && e.Provider == "host.workflow.orchestrator" {
			hasOrchestrator = true
		}
		if e.ID == "workflow-provider" && e.Provider == "host.workflow.provider" && e.Contract == "workflow.provider.v1" && len(e.Requires) == 0 {
			hasOptionalProvider = true
			continue
		}
		withoutOptional = append(withoutOptional, e)
	}
	if !hasOrchestrator || !hasOptionalProvider {
		t.Fatalf("expected both host.workflow.orchestrator and optional host.workflow.provider slot (orch=%v opt=%v)", hasOrchestrator, hasOptionalProvider)
	}
	trimmed := def.Clone()
	trimmed.Entries = withoutOptional
	if err := ValidateDefinition(trimmed); err != nil {
		t.Fatalf("omitting optional workflow-provider slot must keep template valid: %v", err)
	}

	if def.Bundle == nil || def.Bundle.Format != BundleFormat {
		t.Fatalf("external-workflow-hub.v1 missing valid bundle")
	}
	if len(def.Bundle.DeclarativeApps) != 1 || len(def.Bundle.Workflows) != 2 || len(def.Bundle.AgentRoles) != 1 || len(def.Bundle.RecommendedPlugins) != 5 {
		t.Fatalf("unexpected external-workflow-hub.v1 bundle counts: apps=%d wfs=%d roles=%d plugins=%d",
			len(def.Bundle.DeclarativeApps), len(def.Bundle.Workflows), len(def.Bundle.AgentRoles), len(def.Bundle.RecommendedPlugins))
	}

	wpCallCount := 0
	for _, wf := range def.Bundle.Workflows {
		for _, n := range wf.Definition.Nodes {
			if n.Call != nil && n.Call.Capability == "workflow.provider" {
				wpCallCount++
				if !strings.Contains(n.Call.Action, ":") {
					t.Fatalf("workflow %s node %s action=%q must use <bindingId>:<operation>", wf.Key, n.ID, n.Call.Action)
				}
				ref, ok := n.Call.Inputs["connectionRef"].(string)
				if !ok || !connectionRefRe.MatchString(ref) || strings.Contains(ref, "{{") {
					t.Fatalf("workflow %s node %s requires literal vault connectionRef, got %#v", wf.Key, n.ID, n.Call.Inputs["connectionRef"])
				}
				for _, forbidden := range []string{"connection", "secrets", "bindingId"} {
					if _, exists := n.Call.Inputs[forbidden]; exists {
						t.Fatalf("workflow %s node %s must not set %q in inputs", wf.Key, n.ID, forbidden)
					}
				}
			}
		}
	}
	if wpCallCount < 2 {
		t.Fatalf("expected >= 2 workflow.provider call nodes, got %d", wpCallCount)
	}

	// Negative tests mirroring Host vault connectionRef guard.
	for _, tc := range []struct {
		name   string
		mutate func(*Definition)
	}{
		{"missing-connectionRef", func(d *Definition) {
			delete(d.Bundle.Workflows[0].Definition.Nodes[1].Call.Inputs, "connectionRef")
		}},
		{"templated-connectionRef", func(d *Definition) {
			d.Bundle.Workflows[0].Definition.Nodes[1].Call.Inputs["connectionRef"] = "{{input.conn}}"
		}},
		{"inline-connection", func(d *Definition) {
			d.Bundle.Workflows[0].Definition.Nodes[1].Call.Inputs["connection"] = map[string]any{"baseUrl": "https://api.coze.cn"}
		}},
		{"inline-secrets", func(d *Definition) {
			d.Bundle.Workflows[0].Definition.Nodes[1].Call.Inputs["secrets"] = map[string]any{"apiToken": "raw"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cand := def.Clone()
			tc.mutate(&cand)
			if err := ValidateDefinition(cand); !errors.Is(err, ErrInvalidTemplate) {
				t.Fatalf("%s: expected ErrInvalidTemplate, got %v", tc.name, err)
			}
		})
	}
}
