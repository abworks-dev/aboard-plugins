package extension_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	kit "github.com/abworks-dev/aboard-host/pluginsdk/extension"
)

func TestWorkspaceWithoutSearch(t *testing.T) {
	var nodes []kit.Node
	for _, id := range []string{"workflow.engine/1", "tool.calculate/1", "agent.runtime/1", "workflow.branch/1", "human.approval/1", "resource.read/1"} {
		nodes = append(nodes, kit.Node{ID: id, Enabled: true, Version: kit.Version{Major: 1}})
	}
	for _, file := range []string{"order.flow.json", "reading.flow.json", "support.role.json", "quantity.flow.json"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var d struct {
			Requires []string `json:"requires"`
		}
		if json.Unmarshal(raw, &d) != nil || len(d.Requires) == 0 {
			t.Fatal(file)
		}
		n := kit.Node{ID: file, Enabled: true}
		for _, capability := range d.Requires {
			n.Needs = append(n.Needs, kit.Requirement{Relation: kit.Required, Target: capability, Min: kit.Version{Major: 1}, Before: kit.Version{Major: 2}})
		}
		nodes = append(nodes, n)
	}
	nodes = append(nodes, kit.Node{ID: "optional.chat", Enabled: true, Needs: []kit.Requirement{{Target: "knowledge.search/1", Relation: kit.Optional}}})
	report, err := kit.Analyze(nodes)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Blocked) != 3 || len(report.Advisories) != 1 || report.Advisories[0].Consumer != "optional.chat" {
		t.Fatal(report)
	}
	for _, name := range []string{"order.flow.json", "support.role.json", "reading.flow.json"} {
		if !slices.Equal(report.Blocked[name].Path, []string{name, "knowledge.search/1"}) {
			t.Fatal(name, report)
		}
	}
	nodes = append(nodes, kit.Node{ID: "knowledge.search/1", Enabled: true, Version: kit.Version{Major: 1}})
	ready, err := kit.Analyze(nodes)
	if err != nil || len(ready.Blocked) != 0 || len(ready.Advisories) != 0 {
		t.Fatal(ready, err)
	}
}

func TestTwoRestrictionImplementations(t *testing.T) {
	// A response may suppress fields, never select a different workspace or principal.
	c := kit.Context{Installation: "i", Tenant: "t", Principal: "reader", Session: "s", Workspace: "a", Scope: "workspace", OpenEpoch: "e", Action: "summary.read", Binding: "synthetic", GrantRevision: "1", CompositionRevision: "1", PolicyRevision: "1"}
	fields := []string{"title", "state"}
	// Deny-list and allow-list implementations agree on this field set.
	implementations := map[string]func([]string) []string{
		"local-mask": func(_ []string) []string { return []string{"title"} },
		"team-mask": func(available []string) []string {
			var hidden []string
			for _, field := range available {
				if field != "state" {
					hidden = append(hidden, field)
				}
			}
			return hidden
		},
	}
	for id, mask := range implementations {
		response := kit.Restriction{Policy: id, Context: c, Effect: "retain", Hide: mask(fields), Until: 20}
		got := kit.Narrow(10, c, true, fields, []string{id}, []kit.Restriction{response})
		if got.State != "retain" || !slices.Equal(got.Fields, []string{"state"}) {
			t.Fatal(got)
		}
		response.Context.Workspace = "b"
		if kit.Narrow(10, c, true, fields, []string{id}, []kit.Restriction{response}).State != "deny" {
			t.Fatal("crossed workspace")
		}
	}
}
