package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/abworks-dev/aboard-host/pluginsdk/studio"
)

func TestStudioWorker(t *testing.T) {
	worker := os.Getenv("ABOARD_STUDIO_TEST_WORKER")
	if worker == "" {
		t.Skip("set ABOARD_STUDIO_TEST_WORKER to a packaged worker")
	}
	identity, err := readStudioIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if identity.ID != "aboard.workflow.studio" || identity.Version != "2.1.0" {
		t.Fatalf("unexpected Studio handshake identity: %+v", identity)
	}
	for _, test := range []struct {
		name       string
		action     string
		entry      int64
		failedNode int64
		comparison string
		state      string
		cursor     int64
		visits     []int64
	}{
		{"conditional-match", "start", 1, 0, "101/2 == 50.5", "awaitingAgent", 4, []int64{1, 2, 3, 4}},
		{"conditional-miss", "start", 1, 0, "1/3 < 0.33333333333333", "awaitingReview", 5, []int64{1, 2, 3, 5}},
		{"node-failure", "start", 1, 2, "", "awaitingReview", 5, []int64{1, 2, 5}},
		{"agent-resume", "resume", 4, 0, "", "awaitingReview", 5, []int64{4, 5}},
		{"review-accept", "accept", 5, 0, "", "accepted", 0, []int64{5}},
		{"review-reject", "reject", 5, 0, "", "rejected", 0, []int64{5}},
	} {
		t.Run(test.name, func(t *testing.T) {
			graph := studio.EngineGraph{Format: "flow/1", Action: test.action, Entry: test.entry, Nodes: []studio.EngineNode{
				{Kind: "search", Next: 2, Otherwise: 5},
				{Kind: "calculate", Next: 3, Otherwise: 5},
				{Kind: "condition", Next: 4, Otherwise: 5},
				{Kind: "agent", Next: 5},
				{Kind: "review"},
			}}
			var visits []int64
			result := exchange(t, worker, identity, graph, func(node int64) (studio.EngineSignal, error) {
				visits = append(visits, node)
				signal := studio.EngineSignal{OK: node != test.failedNode}
				if node == 3 {
					signal.Comparison = test.comparison
				}
				return signal, nil
			})
			if result.State != test.state || result.Cursor != test.cursor || !slices.Equal(visits, test.visits) {
				t.Fatalf("got result %+v and visits %v, want %s at %d with visits %v", result, visits, test.state, test.cursor, test.visits)
			}
		})
	}
}

func exchange(t *testing.T, worker string, identity studioIdentity, graph studio.EngineGraph, visit studio.EngineVisit) studio.EngineResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, worker)
	if sysRoot := os.Getenv("SystemRoot"); sysRoot != "" {
		cmd.Env = []string{"SystemRoot=" + sysRoot}
	} else {
		cmd.Env = []string{}
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	result, err := studio.Exchange(stdout, stdin, "0123456789abcdef0123456789abcdef", identity.ID, identity.Version, graph, visit)
	if err != nil {
		t.Fatal(err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := stdout.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("expected EOF after engine result, got %d bytes and %v", n, err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	return result
}
