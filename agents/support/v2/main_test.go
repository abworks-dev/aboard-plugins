package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

func TestRolePlans(t *testing.T) {
	data, err := os.ReadFile("vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []sdk.TestVector
	if err := sdk.DecodeStrict(data, &vectors); err != nil || len(vectors) == 0 {
		t.Fatalf("missing valid vectors: %v", err)
	}
	for i, vector := range vectors {
		t.Run(fmt.Sprintf("vector-%d", i+1), func(t *testing.T) {
			if err := sdk.TestExchange(t.Context(), manifest, vector, handlers); err != nil {
				t.Fatal(err)
			}
			var expected bytes.Buffer
			if err := json.Compact(&expected, vector.Output); err != nil {
				t.Fatal(err)
			}
			invokeWorker(t, i+1, vector.Input, expected.Bytes())
		})
	}
}

func TestRoleRefusesInvalidPlans(t *testing.T) {
	wrongRuntime := "pi"
	if role.Runtime == "pi" {
		wrongRuntime = "eino"
	}
	requests := []request{
		{Runtime: wrongRuntime},
		{Runtime: role.Runtime, FollowUp: true, ReadResourceVersion: true},
		{Runtime: role.Runtime, FollowUp: true, SearchKnowledge: true},
		{Runtime: role.Runtime, FollowUp: true, Calculate: true},
	}
	if role.Runtime == "pi" {
		requests = append(requests, request{Runtime: role.Runtime, SearchKnowledge: true}, request{Runtime: role.Runtime, Calculate: true})
	}
	for i, q := range requests {
		input, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		if output, err := plan(t.Context(), input); output != nil || !errors.Is(err, sdk.ErrRejected) {
			t.Fatal("handler accepted an unsupported plan request")
		}
		invokeWorker(t, i+1, input, nil)
	}
}

func TestRoleSchemaAndCancellation(t *testing.T) {
	fields := []string{
		``,
		`,"calculate":null`,
		`,"calculate":false,"prompt":"example"`,
	}
	for _, extra := range fields {
		input := json.RawMessage(fmt.Sprintf(`{"runtime":%q,"followUp":false,"readResourceVersion":false,"searchKnowledge":false%s}`, role.Runtime, extra))
		if output, err := plan(t.Context(), input); err == nil || output != nil {
			t.Fatal("handler accepted an input outside the action schema")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if output, err := plan(ctx, nil); output != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("canceled request produced a plan")
	}
}

func invokeWorker(t *testing.T, operation int, input, expected json.RawMessage) {
	t.Helper()
	worker := os.Getenv("ABOARD_SUPPORT_WORKER")
	if worker == "" {
		t.Fatal("verification requires the compiled worker")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, worker)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := context.AfterFunc(ctx, func() {
		_ = stdin.Close()
		_ = stdout.Close()
	})
	defer stop()
	output, exchangeErr := sdk.Exchange(ctx, stdout, stdin, manifest.Actions[0], fmt.Sprintf("%032x", operation), input)
	_ = stdin.Close()
	if expected == nil && !errors.Is(exchangeErr, sdk.ErrRejected) || expected != nil && exchangeErr != nil {
		cancel()
		_ = cmd.Wait()
		t.Fatalf("unexpected exchange result: %v", exchangeErr)
	}
	if extra, err := io.ReadAll(io.LimitReader(stdout, 1)); err != nil || len(extra) != 0 {
		cancel()
		_ = cmd.Wait()
		t.Fatal("expected EOF on worker stdout after the reply")
	}
	err = cmd.Wait()
	if expected == nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("expected rejection exit: %v", err)
		}
	} else if err != nil || !bytes.Equal(output, expected) {
		t.Fatalf("got %s, %v; want %s", output, err, expected)
	}
}
