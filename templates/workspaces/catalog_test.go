package workspaces

import (
	"crypto/sha256"
	"encoding/json"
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
	if len(idx.Templates) != 4 || len(defs) != 4 {
		t.Fatalf("expected 4 templates, got %d / %d", len(idx.Templates), len(defs))
	}

	expected := map[string]struct {
		id      string
		version string
		digest  string
		purpose string
		labels  []string
	}{
		"guest.v1": {
			id:      "02f12b64-bb94-40e4-8011-8b905ab01b71",
			version: "1",
			digest:  "7b48d214dd8a20f932a57929ad558a1e98abf44f15129cdd2996bc8836f69a7e",
			purpose: "为读书会分组和讨论安排建立独立空间",
			labels:  []string{},
		},
		"research.v1": {
			id:      "e5b366f7-82ad-4790-bf16-4e97c2a613da",
			version: "1",
			digest:  "6e5812961dad96a76690325aa27255eb9b0c315f3a352ff380199f2c892b43a2",
			purpose: "检索资料，摘录原文并整理研读成果",
			labels:  []string{"资料检索", "检索与摘录"},
		},
		"xianyu.v1": {
			id:      "767d67f3-0bc6-4123-9d71-9543eb43fd19",
			version: "1",
			digest:  "7ea764e720f36928e6fd04286f1b1575e21a0f69f8c07c6f28fd83263a43f8c6",
			purpose: "管理商品资料、核算成本并整理商品文案",
			labels:  []string{"商品资料检索", "客服资料摘录", "运营资料统计"},
		},
		"xianyu.v2": {
			id:      "767d67f3-0bc6-4123-9d71-9543eb43fd19",
			version: "2",
			digest:  "1ecf9d98bdb65f4084ef68e00ddce14282c7a58c068172916be7fb90d024e01b",
			purpose: "管理商品资料、核算成本并整理商品文案",
			labels:  []string{"商品资料检索", "客服资料摘录", "售后依据复核", "运营资料统计"},
		},
	}

	for i, d := range defs {
		want, ok := expected[d.Key]
		if !ok {
			t.Fatalf("unexpected template key: %s", d.Key)
		}
		raw, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		gotDigest := fmt.Sprintf("%x", sha256.Sum256(raw))
		if d.ID != want.id || d.Version != want.version || gotDigest != want.digest {
			t.Fatalf("%s identity/digest drift: id=%s ver=%s digest=%s want=%s", d.Key, d.ID, d.Version, gotDigest, want.digest)
		}
		meta := idx.Templates[i]
		if meta.ContentDigest != want.digest || meta.Purpose != want.purpose || !slices.Equal(meta.EntryLabels, want.labels) {
			t.Fatalf("%s index metadata mismatch: %+v", d.Key, meta)
		}
	}

	// Verify Clone deep-copies entries and requires slices.
	cp := defs[1].Clone()
	cp.Entries[1].Requires[0] = "mutated"
	if defs[1].Entries[1].Requires[0] != "knowledge" {
		t.Fatal("Clone failed to isolate Requires slice")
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
