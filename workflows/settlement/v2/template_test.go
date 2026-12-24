package main

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

func TestSettlementTemplate(t *testing.T) {
	var template struct {
		ID             string `json:"id"`
		PackageID      string `json:"packageId"`
		PackageVersion string `json:"packageVersion"`
		ActionID       string `json:"actionId"`
		Layout         string `json:"layout"`
		Nodes          []struct {
			Kind    string `json:"kind"`
			Initial int    `json:"initial"`
			Places  int    `json:"places"`
		} `json:"nodes"`
	}
	data, err := os.ReadFile("node-template.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := sdk.DecodeStrict(data, &template); err != nil {
		t.Fatal(err)
	}
	if template.ID != "order-settlement" || template.PackageID != manifest.ID || template.PackageVersion != manifest.Version ||
		template.ActionID != manifest.Actions[0].ID || template.Layout != "vertical" || len(template.Nodes) != 4 {
		t.Fatal("settlement template identity or layout differs from the declaration")
	}
	steps := []struct {
		kind       string
		initial    int
		expression string
		expected   string
	}{
		{"units", 3, "(%s)*%d", `{"code":"ok","exact":"105/2","decimal":"52.5","rounded":false}`},
		{"deduct", 200, "(%s)-%d/100", `{"code":"ok","exact":"101/2","decimal":"50.5","rounded":false}`},
		{"fee", 500, "(%s)*(10000+%d)/10000", `{"code":"ok","exact":"2121/40","decimal":"53.03","rounded":true}`},
		{"split", 2, "(%s)/%d", `{"code":"ok","exact":"2121/80","decimal":"26.51","rounded":true}`},
	}
	previousExact := "17.5"
	for i, step := range steps {
		node := template.Nodes[i]
		if node.Kind != step.kind || node.Initial != step.initial || node.Places != 2 {
			t.Fatalf("unexpected template node %d", i)
		}
		expression := fmt.Sprintf(step.expression, previousExact, node.Initial)
		input, err := json.Marshal(map[string]any{"expression": expression, "places": node.Places})
		if err != nil {
			t.Fatal(err)
		}
		output, err := handlers[template.ActionID](t.Context(), input)
		if err != nil || string(output) != step.expected {
			t.Fatalf("%s: got %s, %v", step.kind, output, err)
		}
		var result answer
		if err := json.Unmarshal(output, &result); err != nil {
			t.Fatal(err)
		}
		previousExact = result.Exact
	}
}
