package main

import (
	"context"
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
