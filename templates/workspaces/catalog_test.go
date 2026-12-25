package workspaces

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestFrozenTemplateCatalogAndDigests(t *testing.T) {
	idx, defs, err := LoadCatalog()
	if err != nil {
		t.Fatalf("LoadCatalog failed: %v", err)
	}
	if len(idx.Templates) != 0 || len(defs) != 0 {
		t.Fatalf("expected retired legacy v1 templates removed (0 templates), got %d / %d", len(idx.Templates), len(defs))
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
