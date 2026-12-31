package main

import (
	"encoding/json"
	"os"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

func TestHelloToolManifestAndGreetHandler(t *testing.T) {
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m sdk.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m.Platform = sdk.PlatformWindowsAMD64
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest.json invalid: %v", err)
	}
	if m.Publisher != "example" || m.ID != "example.hello.tool" {
		t.Fatalf("unexpected non-official identity: publisher=%q id=%q", m.Publisher, m.ID)
	}

	out, err := greetHandler(t.Context(), json.RawMessage(`{"name":"Aboard"}`))
	if err != nil {
		t.Fatalf("greetHandler failed: %v", err)
	}
	var resp struct {
		Greeting  string `json:"greeting"`
		RuneCount int    `json:"runeCount"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Greeting != "Hello, Aboard!" || resp.RuneCount != 14 {
		t.Fatalf("unexpected greeting output: %+v", resp)
	}

	if _, err := greetHandler(t.Context(), json.RawMessage(`{"name":"   "}`)); err == nil {
		t.Fatalf("expected blank name to be rejected")
	}
}
