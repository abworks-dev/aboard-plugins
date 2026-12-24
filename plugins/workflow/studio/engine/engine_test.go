package eino

import (
	"context"
	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"slices"
	"testing"
)

func TestGraph(t *testing.T) {
	g := sdk.EngineGraph{Format: "flow/1", Nodes: []sdk.EngineNode{{Kind: "search", Next: 2, Otherwise: 5}, {Kind: "calculate", Next: 3, Otherwise: 5}, {Kind: "condition", Next: 4, Otherwise: 5}, {Kind: "agent", Next: 5}, {Kind: "review"}}}
	for _, tc := range []struct {
		action        string
		entry, failed int64
		expr, state   string
		cursor        int64
		path          []int64
	}{
		{"start", 1, 0, "101/2 == 50.5", "awaitingAgent", 4, []int64{1, 2, 3, 4}},
		{"start", 1, 0, "1/3 < 0.33333333333333", "awaitingReview", 5, []int64{1, 2, 3, 5}},
		{"start", 1, 1, "", "awaitingReview", 5, []int64{1, 5}},
		{"start", 1, 2, "", "awaitingReview", 5, []int64{1, 2, 5}},
		{"resume", 4, 0, "", "awaitingReview", 5, []int64{4, 5}},
		{"accept", 5, 0, "", "accepted", 0, []int64{5}},
		{"reject", 5, 0, "", "rejected", 0, []int64{5}},
	} {
		g.Entry, g.Action = tc.entry, tc.action
		var path []int64
		got, e := run(t.Context(), g, func(i int64) (sdk.EngineSignal, error) {
			path = append(path, i)
			v := sdk.EngineSignal{OK: i != tc.failed}
			if i == 3 {
				v.Comparison = tc.expr
			}
			return v, nil
		})
		if e != nil || !slices.Equal(path, tc.path) || got.State != tc.state || got.Cursor != tc.cursor {
			t.Fatalf("%s %v %v %v", tc.action, got, path, e)
		}
	}
}
func TestBounded(t *testing.T) {
	g := sdk.EngineGraph{Format: "flow/1", Entry: 1, Action: "start"}
	for i := int64(1); i <= 16; i++ {
		g.Nodes = append(g.Nodes, sdk.EngineNode{Kind: "condition", Next: (i + 1) % 17})
	}
	n := 0
	v := func(int64) (sdk.EngineSignal, error) { n++; return sdk.EngineSignal{Comparison: "1==1"}, nil }
	if result, e := run(t.Context(), g, v); e != nil || result.State != "completed" || n != 16 {
		t.Fatal(result, e, n)
	}
	c, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := run(c, g, v); e == nil {
		t.Fatal("canceled")
	}
	g.Nodes[3].Next = 2
	if _, e := run(t.Context(), g, v); e == nil || n != 16 {
		t.Fatal("cycle")
	}
}
