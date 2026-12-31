package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const (
	difyAction = "external.knowledge.dify.retrieve"
	ragAction  = "external.knowledge.ragflow.retrieve"
	difyOK     = `{"query":{"content":"omitted-marker"},"records":[{"score":0.92,"segment":{"id":"c1","document_id":"d1","document":{"id":"d1","name":"guide.txt","doc_metadata":{"api_key":"omitted-marker"}},"content":"退款规则","enabled":true,"error":null,"status":"completed"},"child_chunks":[]}]}`
	ragOK      = `{"code":0,"data":{"chunks":[{"dataset_id":"ds-1","document_id":"d1","id":"c1","document_keyword":"guide.txt","content":"退款规则","highlight":"omitted-marker","similarity":0.92}],"total":1}}`
)

func callOnline(t *testing.T, action, response string, limit int) (json.RawMessage, error) {
	t.Helper()
	fn := handlers[action]
	if fn == nil {
		t.Fatalf("missing retrieval action %s", action)
	}
	return fn(t.Context(), mustRaw(t, map[string]any{"datasetId": "ds-1", "limit": limit, "responseJson": response}))
}

func onlineHits(t *testing.T, action, response string, limit int) []map[string]any {
	t.Helper()
	raw, err := callOnline(t, action, response, limit)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		DatasetID string `json:"datasetId"`
		HitsJSON  string `json:"hitsJson"`
	}
	if sdk.DecodeStrict(raw, &out) != nil || out.DatasetID != "ds-1" || strings.Contains(string(raw), "omitted-marker") {
		t.Fatal("unexpected dataset, output schema or vendor metadata disclosure")
	}
	var hits []map[string]any
	if err = json.Unmarshal([]byte(out.HitsJSON), &hits); err != nil || hits == nil {
		t.Fatal("expected a JSON hits array")
	}
	return hits
}

func TestOnlineVendorResponses(t *testing.T) {
	for action, response := range map[string]string{difyAction: difyOK, ragAction: ragOK} {
		t.Run(action, func(t *testing.T) {
			hits := onlineHits(t, action, response, 1)
			if len(hits) != 1 || len(hits[0]) != 5 || hits[0]["score"] != 0.92 || hits[0]["title"] != "guide.txt" ||
				hits[0]["documentId"] != "d1" || hits[0]["chunkId"] != "c1" || hits[0]["snippet"] != "退款规则" {
				t.Fatal("vendor response was not projected to the five unverified fields")
			}
		})
	}
	for action, response := range map[string]string{difyAction: `{"records":[]}`, ragAction: `{"code":0,"data":{"chunks":[]}}`} {
		if hits := onlineHits(t, action, response, 2); len(hits) != 0 {
			t.Fatal("expected zero results")
		}
	}
}

func TestOnlineRejectsInvalidResponses(t *testing.T) {
	replace := func(input, from, to string) string { return strings.Replace(input, from, to, 1) }
	for _, tc := range []struct{ name, action, response string }{
		{"wrong-vendor", difyAction, ragOK},
		{"api-error", ragAction, `{"code":102,"message":"omitted-marker","data":{"chunks":[]}}`},
		{"missing-code", ragAction, `{"data":{"chunks":[]}}`},
		{"missing-array", ragAction, `{"code":0,"data":{}}`},
		{"dify-error", difyAction, `{"code":"unauthorized","message":"omitted-marker","records":[]}`},
		{"null-records", difyAction, `{"records":null}`},
		{"ambiguous-envelope", difyAction, `{"records":[],"records":[]}`},
		{"bad-dataset", ragAction, replace(ragOK, "ds-1", "ds-2")},
		{"missing-dataset", ragAction, replace(ragOK, `"dataset_id":"ds-1",`, "")},
		{"record-dataset", difyAction, replace(difyOK, `"score"`, `"dataset_id":"ds-2","score"`)},
		{"segment-dataset", difyAction, replace(difyOK, `"document_id"`, `"dataset_id":"ds-2","document_id"`)},
		{"conflicting-documents", difyAction, replace(difyOK, `"id":"d1"`, `"id":"d2"`)},
		{"disabled", difyAction, replace(difyOK, `"enabled":true`, `"enabled":false`)},
		{"missing-chunk-id", difyAction, replace(difyOK, `"id":"c1",`, "")},
		{"bad-id", ragAction, replace(ragOK, "d1", "a/b")},
		{"no-title", ragAction, replace(ragOK, "guide.txt", "  ")},
		{"no-snippet", difyAction, replace(difyOK, "退款规则", "")},
		{"missing-score", difyAction, replace(difyOK, `"score":0.92,`, "")},
		{"negative", ragAction, replace(ragOK, "0.92", "-0.1")},
		{"too-large", difyAction, replace(difyOK, "0.92", "1.01")},
		{"overflow", ragAction, replace(ragOK, "0.92", "1e999")},
		{"wrong-type", ragAction, replace(ragOK, "0.92", `"0.92"`)},
		{"over-bytes", difyAction, replace(difyOK, "退款规则", strings.Repeat("文", 34000))},
		{"over-runes", difyAction, replace(difyOK, "退款规则", strings.Repeat("x", 65536))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := callOnline(t, tc.action, tc.response, 2)
			if err == nil || raw != nil || strings.Contains(err.Error(), "omitted-marker") {
				t.Fatal("invalid response accepted or disclosed")
			}
		})
	}
}

func TestOnlineRetainsUpstreamRankingAndChecksAllReturnedIdentities(t *testing.T) {
	const first = `{"dataset_id":"ds-1","document_id":"d","id":"c1","document_keyword":"guide.txt","content":"one","similarity":0}`
	const second = `{"dataset_id":"ds-1","document_id":"d","id":"c2","document_keyword":"guide.txt","content":"two","similarity":1}`
	pair := func(next string) string {
		return `{"code":0,"data":{"chunks":[` + first + "," + next + `]}}`
	}
	hits := onlineHits(t, ragAction, pair(second), 1)
	if len(hits) != 1 || hits[0]["chunkId"] != "c1" || hits[0]["score"] != float64(0) {
		t.Fatal("display limit did not respect upstream ordering or zero score")
	}
	for _, next := range []string{
		first, strings.Replace(second, "c2", "c1", 1),
		strings.Replace(second, "guide.txt", "other.txt", 1),
		strings.Replace(second, "ds-1", "ds-2", 1),
	} {
		if _, err := callOnline(t, ragAction, pair(next), 1); err == nil {
			t.Fatal("conflicting or mis-scoped chunk beyond limit was ignored")
		}
	}
}

func TestOnlineClipsByCodePoint(t *testing.T) {
	text := strings.Repeat("📚", 2049)
	response := strings.NewReplacer("退款规则", text, "guide.txt", strings.Repeat("汉", 257)).Replace(difyOK)
	hits := onlineHits(t, difyAction, response, 1)
	if len(hits) != 1 || hits[0]["snippet"] != strings.Repeat("📚", 2048) || hits[0]["title"] != strings.Repeat("汉", 256) {
		t.Fatal("snippet or title not clipped on a Unicode boundary")
	}
}

func TestOnlineBoundedHostInput(t *testing.T) {
	for _, bound := range []int{0, 11} {
		if _, err := callOnline(t, difyAction, difyOK, bound); err == nil {
			t.Fatal("invalid limit was accepted")
		}
	}
	fn := handlers[difyAction]
	if fn == nil {
		t.Fatal("missing Dify handler")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	input := map[string]any{"datasetId": "ds-1", "limit": 1, "responseJson": difyOK}
	if _, err := fn(ctx, mustRaw(t, input)); err == nil {
		t.Fatal("cancelled request accepted")
	}
	input["connection"] = map[string]any{"apiKey": "omitted-marker"}
	if _, err := fn(t.Context(), mustRaw(t, input)); err == nil {
		t.Fatal("unexpected connection accepted")
	}
}
