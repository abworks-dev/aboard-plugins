package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

func TestAuthorVectors(t *testing.T) {
	var manifest sdk.Manifest
	readFixture(t, "manifest.json", &manifest)
	var vectors []sdk.TestVector
	readFixture(t, "vectors.json", &vectors)
	for _, vector := range vectors {
		t.Run(vector.Action, func(t *testing.T) {
			if err := sdk.TestExchange(t.Context(), manifest, vector, handlers); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBuiltWorker(t *testing.T) {
	worker := os.Getenv("ABOARD_ARTIFACT_WORKER")
	if worker == "" {
		t.Skip("build verification supplies the worker executable")
	}
	var manifest sdk.Manifest
	readFixture(t, "manifest.json", &manifest)
	var vectors []sdk.TestVector
	readFixture(t, "vectors.json", &vectors)
	for index, vector := range vectors {
		for _, action := range manifest.Actions {
			if action.ID == vector.Action {
				t.Run(vector.Action, func(t *testing.T) {
					checkWorker(t, worker, action, fmt.Sprintf("%032x", index+1), vector)
				})
			}
		}
	}
}

func readFixture(t *testing.T, name string, target any) {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := sdk.DecodeStrict(data, target); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
}

func checkWorker(t *testing.T, worker string, action sdk.Action, operationID string, vector sdk.TestVector) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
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
	result, exchangeErr := sdk.Exchange(ctx, stdout, stdin, action, operationID, vector.Input)
	_ = stdin.Close()
	if exchangeErr != nil {
		cancel()
		_ = cmd.Wait()
		t.Fatal(exchangeErr)
	}
	extra, readErr := io.ReadAll(io.LimitReader(stdout, 1))
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if readErr != nil || len(extra) != 0 {
		t.Fatalf("expected stdout EOF after reply, read %d extra bytes: %v", len(extra), readErr)
	}
	var expected bytes.Buffer
	if err := json.Compact(&expected, vector.Output); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(result, expected.Bytes()) {
		t.Fatalf("unexpected result: got %s, want %s", result, expected.Bytes())
	}
}
