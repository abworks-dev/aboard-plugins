// SPDX-License-Identifier: Apache-2.0
package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

func TestFastPlanMatchesDeclaredAction(t *testing.T) {
	data, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m sdk.Manifest
	if err := sdk.DecodeStrict(data, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Actions) != 1 || m.Actions[0].ID != actionID || m.Actions[0].Scope != "workspace" || m.Permissions != nil {
		t.Fatal("expected exactly one workspace action and no extra permissions")
	}
	for _, tc := range []request{{"　合成资料 ", 1, 1}, {strings.Repeat("📚", 512), 10, 50}} {
		raw, err := json.Marshal(tc)
		if err != nil || m.Actions[0].Input.Check(raw) != nil {
			t.Fatal("valid input rejected by schema")
		}
		out, err := prepare(t.Context(), raw)
		if err != nil || m.Actions[0].Output.Check(out) != nil {
			t.Fatal("valid search plan rejected")
		}
		var got plan
		if sdk.DecodeStrict(out, &got) != nil || got.Mode != "fast" || got.ServiceVersion != "1.0.5" ||
			got.Query != strings.TrimSpace(tc.Query) || got.SourceCount != tc.SourceCount || got.Limit != tc.Limit {
			t.Fatal("plan changed the selection or failed to pin the version, mode or normalized query")
		}
	}
}

func TestRejectsUnboundedOrCallerControlledSearch(t *testing.T) {
	for label, raw := range map[string]string{
		"missing-sources":  `{"query":"q","limit":1}`,
		"empty-sources":    `{"query":"q","limit":1,"sourceCount":0}`,
		"too-many-sources": `{"query":"q","limit":1,"sourceCount":51}`,
		"zero-limit":       `{"query":"q","limit":0,"sourceCount":1}`,
		"over-limit":       `{"query":"q","limit":11,"sourceCount":1}`,
		"fractional-limit": `{"query":"q","limit":1.3,"sourceCount":1}`,
		"empty-query":      `{"query":"　 ","limit":1,"sourceCount":1}`,
		"query-too-long":   `{"query":"` + strings.Repeat("问", 513) + `","limit":1,"sourceCount":1}`,
		"nul":              `{"query":"a\u0000b","limit":1,"sourceCount":1}`,
		"control":          `{"query":"a\nb","limit":1,"sourceCount":1}`,
		"duplicate":        `{"query":"q","query":"v","limit":1,"sourceCount":1}`,
		"deep":             `{"query":"q","limit":1,"sourceCount":1,"mode":"deep"}`,
		"path":             `{"query":"q","limit":1,"sourceCount":1,"paths":["omitted-marker"]}`,
		"service":          `{"query":"q","limit":1,"sourceCount":1,"serviceVersion":"2"}`,
		"endpoint":         `{"query":"q","limit":1,"sourceCount":1,"url":"omitted-marker"}`,
		"credential":       `{"query":"q","limit":1,"sourceCount":1,"apiKey":"omitted-marker"}`,
	} {
		t.Run(label, func(t *testing.T) {
			out, err := prepare(t.Context(), json.RawMessage(raw))
			if !errors.Is(err, errInvalidSearch) || out != nil {
				t.Fatal("invalid search generated a plan or exposed a diagnostic")
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := prepare(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
}
