package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"github.com/abworks-dev/aboard-host/pluginsdk/process"
)

func TestStudioWorker(t *testing.T) {
	worker := os.Getenv("ABOARD_STUDIO_TEST_WORKER")
	if worker == "" {
		t.Skip("set ABOARD_STUDIO_TEST_WORKER to a packaged worker")
	}
	engine, err := studioEngine()
	if err != nil {
		t.Fatal(err)
	}
	if engine.Manifest.Package.ID != "aboard.workflow.studio" || engine.Manifest.Package.Version != "2.0.0" || engine.Manifest.Provider != "workflow.studio" {
		t.Fatal("unexpected Studio handshake identity")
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
			graph := sdk.EngineGraph{Format: "flow/1", Action: test.action, Entry: test.entry, Nodes: []sdk.EngineNode{
				{Kind: "search", Next: 2, Otherwise: 5},
				{Kind: "calculate", Next: 3, Otherwise: 5},
				{Kind: "condition", Next: 4, Otherwise: 5},
				{Kind: "agent", Next: 5},
				{Kind: "review"},
			}}
			var visits []int64
			result := exchange(t, worker, engine.Manifest, graph, func(node int64) (sdk.EngineSignal, error) {
				visits = append(visits, node)
				signal := sdk.EngineSignal{OK: node != test.failedNode}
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

func exchange(t *testing.T, worker string, manifest sdk.Manifest, graph sdk.EngineGraph, visit sdk.EngineVisit) sdk.EngineResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, worker)
	cmd.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot")}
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
	result, err := process.ExchangeEngine(stdout, stdin, "0123456789abcdef0123456789abcdef", manifest, graph, visit)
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
