package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

func TestStarterVectors(t *testing.T) {
	rawManifest, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m sdk.Manifest
	if err := sdk.DecodeStrict(rawManifest, &m); err != nil {
		t.Fatal(err)
	}
	m.Platform = "windows-amd64"
	rawVectors, err := os.ReadFile("vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []sdk.TestVector
	if err := sdk.DecodeStrict(rawVectors, &vectors); err != nil {
		t.Fatal(err)
	}
	for i, v := range vectors {
		if err := sdk.TestExchange(context.Background(), m, v, handlers); err != nil {
			t.Fatalf("vector %d failed: %v", i+1, err)
		}
	}
}

func TestStarterMemoSaveWithHostKV(t *testing.T) {
	rawManifest, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m sdk.Manifest
	if err := sdk.DecodeStrict(rawManifest, &m); err != nil {
		t.Fatal(err)
	}
	m.Platform = "windows-amd64"
	var action sdk.Action
	for _, a := range m.Actions {
		if a.ID == "metrics.memo-save" {
			action = a
			break
		}
	}
	if action.ID == "" {
		t.Fatal("metrics.memo-save action not found")
	}

	stored := map[string]string{}
	ctx := context.Background()
	requests, send := io.Pipe()
	receive, responses := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := sdk.ServeWithOptions(ctx, requests, responses, handlers, sdk.ServeOptions{MaxFrameBytes: 2 << 20})
		_ = requests.CloseWithError(err)
		_ = responses.CloseWithError(err)
		done <- err
	}()

	got, err := sdk.ExchangeWithOptions(
		ctx,
		receive,
		send,
		action,
		"0123456789abcdef0123456789abcdef",
		json.RawMessage(`{"key":"sprint-1","note":"hello kv"}`),
		sdk.ExchangeOptions{
			MaxFrameBytes: m.EffectiveMaxFrameBytes(),
			HostCall: func(_ context.Context, req sdk.HostCallRequest) (json.RawMessage, error) {
				if req.Method != sdk.MethodKVPut {
					return nil, sdk.NewToolError(sdk.CodePermissionDenied, "unexpected method")
				}
				var p sdk.KVPutParams
				if err := sdk.DecodeStrict(req.Params, &p); err != nil {
					return nil, err
				}
				raw, err := base64.StdEncoding.DecodeString(p.ValueBase64)
				if err != nil {
					return nil, err
				}
				stored[p.Key] = string(raw)
				return json.Marshal(sdk.KVPutResult{
					Key:       p.Key,
					Version:   1,
					SizeBytes: int64(len(raw)),
					UpdatedAt: "2026-12-26T09:00:00Z",
				})
			},
		},
	)
	_ = send.CloseWithError(err)
	_ = receive.CloseWithError(err)
	if serveErr := <-done; serveErr != nil {
		t.Fatalf("serve failed: %v", serveErr)
	}
	if err != nil {
		t.Fatalf("ExchangeWithOptions failed: %v", err)
	}
	if stored["memo:sprint-1"] != "hello kv" {
		t.Fatalf("KV broker did not receive saved memo: %+v", stored)
	}
	var resp struct {
		Key       string `json:"key"`
		Version   int64  `json:"version"`
		SizeBytes int64  `json:"sizeBytes"`
	}
	if err := sdk.DecodeStrict(got, &resp); err != nil || resp.Key != "memo:sprint-1" || resp.Version != 1 || resp.SizeBytes != 8 {
		t.Fatalf("unexpected memo_save response: %s", string(got))
	}
}
