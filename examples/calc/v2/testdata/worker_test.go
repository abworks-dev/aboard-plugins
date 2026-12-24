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
	"strings"
	"testing"
	"time"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

func TestBuiltWorkerAndHandler(t *testing.T) {
	fixture, err := os.ReadFile("vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []sdk.TestVector
	if err := sdk.DecodeStrict(fixture, &vectors); err != nil || len(vectors) == 0 {
		t.Fatalf("missing vectors: %v", err)
	}
	for i, vector := range vectors {
		t.Run(fmt.Sprintf("vector-%d", i+1), func(t *testing.T) {
			if err := sdk.TestExchange(t.Context(), manifest, vector, handlers); err != nil {
				t.Fatal(err)
			}
			checkWorker(t, i+1, vector.Input, vector.Output)
		})
	}
}

func TestInvalidRequests(t *testing.T) {
	for _, input := range []string{
		`{"expression":"1"}`,
		`{"expression":"1","places":0.1}`,
		`{"expression":"1","places":1.00000000000000001}`,
		`{"expression":"1","places":2,"extra":0}`,
		`{"expression":"1","expression":"2","places":2}`,
		`{"expression":"` + strings.Repeat("1", 513) + `","places":2}`,
	} {
		if _, err := calculate(t.Context(), json.RawMessage(input)); err == nil {
			t.Fatal("the handler accepted an input outside the schema")
		}
	}
	for i, input := range []string{
		`{"expression":"   ","places":0}`,
		`{"expression":"1\t+2","places":0}`,
		`{"expression":"1","places":-1}`,
		`{"expression":"1","places":41}`,
	} {
		checkWorker(t, i+1, json.RawMessage(input), nil)
	}
}

func checkWorker(t *testing.T, index int, input, want json.RawMessage) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	worker := os.Getenv("ABOARD_ARTIFACT_WORKER")
	if worker == "" {
		t.Fatal("verification needs the compiled worker")
	}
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
	output, exchangeErr := sdk.Exchange(ctx, stdout, stdin, manifest.Actions[0], fmt.Sprintf("%032x", index), input)
	_ = stdin.Close()
	if want == nil && !errors.Is(exchangeErr, sdk.ErrRejected) || want != nil && exchangeErr != nil {
		cancel()
		_ = cmd.Wait()
		t.Fatalf("unexpected exchange result: %v", exchangeErr)
	}
	extra, readErr := io.ReadAll(io.LimitReader(stdout, 1))
	if readErr != nil || len(extra) != 0 {
		cancel()
		_ = cmd.Wait()
		t.Fatalf("expected stdout EOF after reply, read %d extra bytes: %v", len(extra), readErr)
	}
	if err := cmd.Wait(); want == nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("expected rejection exit: %v", err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	if want != nil {
		var expected bytes.Buffer
		if err := json.Compact(&expected, want); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(output, expected.Bytes()) {
			t.Fatalf("got %s, want %s", output, expected.Bytes())
		}
	}
}
