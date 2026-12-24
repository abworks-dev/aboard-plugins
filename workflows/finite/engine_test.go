package finite

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
)

func TestExact(t *testing.T) {
	for _, expr := range []string{"1/3 > 0.3", "1/2 == 0.5", "+3.00 == 3", "-1/3 <= -0.33", "0 != 1", "9007199254740993 > 9007199254740992", "0.1 >= 1/10", "-1 < 0"} {
		if ok, e := compare(expr); !ok || e != nil {
			t.Error(expr, e)
		}
	}
	for _, expr := range []string{"1/2 == .5", "1/0 < 3", "2e3 == 2000", "1;2", "1/2/3 < 1", strings.Repeat("1", 4096) + "==1"} {
		if _, e := compare(expr); e == nil {
			t.Fatal(expr)
		}
	}
}
func TestCheckpoints(t *testing.T) {
	g := sdk.EngineGraph{Format: "flow/1", Nodes: []sdk.EngineNode{{Kind: "search", Next: 2, Otherwise: 4}, {Kind: "condition", Next: 3, Otherwise: 4}, {Kind: "agent", Next: 4}, {Kind: "review"}}}
	for _, c := range []struct {
		entry        int64
		action, expr string
		found        bool
		path         []int64
		out          sdk.EngineResult
	}{
		{1, "start", "1/3 > 0.3", true, []int64{1, 2, 3}, sdk.EngineResult{State: "awaitingAgent", Cursor: 3}},
		{1, "start", "1/3 < 0.3", true, []int64{1, 2, 4}, sdk.EngineResult{State: "awaitingReview", Cursor: 4}},
		{1, "start", "", false, []int64{1, 4}, sdk.EngineResult{State: "awaitingReview", Cursor: 4}},
		{3, "resume", "", true, []int64{3, 4}, sdk.EngineResult{State: "awaitingReview", Cursor: 4}},
		{4, "accept", "", true, []int64{4}, sdk.EngineResult{State: "accepted"}},
		{4, "reject", "", true, []int64{4}, sdk.EngineResult{State: "rejected"}},
	} {
		g.Action, g.Entry = c.action, c.entry
		var path []int64
		out, e := Plugin().Run(t.Context(), g, func(i int64) (sdk.EngineSignal, error) {
			path = append(path, i)
			if i == 2 {
				return sdk.EngineSignal{Comparison: c.expr}, nil
			}
			return sdk.EngineSignal{OK: i != 1 || c.found}, nil
		})
		if Profile == "auto" {
			if e == nil || len(path) > 0 {
				t.Fatal("review in graph")
			}
			continue
		}
		if e != nil || out != c.out || !reflect.DeepEqual(path, c.path) {
			t.Fatal(out, path, e)
		}
	}
}
func TestForward(t *testing.T) {
	g := sdk.EngineGraph{Format: "flow/1", Action: "start", Entry: 1, Nodes: []sdk.EngineNode{{Kind: "calculate", Otherwise: 2}, {Kind: "condition"}}}
	run := Plugin().Run
	out, e := run(t.Context(), g, func(i int64) (sdk.EngineSignal, error) {
		if i == 1 {
			return sdk.EngineSignal{}, nil
		}
		return sdk.EngineSignal{Comparison: "1 < 0"}, nil
	})
	if e != nil || out.State != "completed" {
		t.Fatal(out, e)
	}
	g.Nodes = g.Nodes[:1]
	g.Nodes[0].Otherwise = 0
	out, e = run(t.Context(), g, func(int64) (sdk.EngineSignal, error) { return sdk.EngineSignal{}, nil })
	if e != nil || out.State != "failed" {
		t.Fatal(out, e)
	}
	g.Nodes[0].Otherwise = 1
	if _, e = run(t.Context(), g, func(int64) (sdk.EngineSignal, error) { t.Fatal("back edge"); return sdk.EngineSignal{}, nil }); e == nil {
		t.Fatal("bad graph")
	}
}
func TestBoundAndCutoff(t *testing.T) {
	g := sdk.EngineGraph{Format: "flow/1", Action: "start", Entry: 1, Nodes: make([]sdk.EngineNode, 16)}
	for i := range g.Nodes {
		g.Nodes[i] = sdk.EngineNode{Kind: "calculate", Next: int64((i + 2) % 17)}
	}
	run := Plugin().Run
	count := 0
	visit := func(i int64) (sdk.EngineSignal, error) { count++; return sdk.EngineSignal{OK: true}, nil }
	if v, e := run(t.Context(), g, visit); e != nil || count != 16 || v.State != "completed" {
		t.Fatal(v, count, e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, e := run(ctx, g, func(i int64) (sdk.EngineSignal, error) { cancel(); return visit(i) }); !errors.Is(e, context.Canceled) || count != 17 {
		t.Fatal(count, e)
	}
	if _, e := run(t.Context(), g, func(i int64) (sdk.EngineSignal, error) { count++; return sdk.EngineSignal{}, context.DeadlineExceeded }); !errors.Is(e, context.DeadlineExceeded) || count != 18 {
		t.Fatal("retry", count, e)
	}
	g.Nodes[15].Next = 17
	g.Nodes = append(g.Nodes, sdk.EngineNode{Kind: "calculate"})
	if _, e := run(t.Context(), g, visit); e == nil || count != 18 {
		t.Fatal("oversized graph")
	}
}
