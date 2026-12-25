package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const (
	testWireOpID  = "0123456789abcdef0123456789abcdef"
	testOrderOpID = "759507c9-f40a-4fc7-b05a-9c6f0beebaf6"
)

func loadManifestForTest(t *testing.T) sdk.Manifest {
	t.Helper()
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m sdk.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m.Platform = "windows-amd64"
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest validation failed: %v", err)
	}
	return m
}

func actionByID(t *testing.T, m sdk.Manifest, id string) sdk.Action {
	t.Helper()
	for _, a := range m.Actions {
		if a.ID == id {
			return a
		}
	}
	t.Fatalf("missing action %s", id)
	return sdk.Action{}
}

func exchangeAction(t *testing.T, action sdk.Action, input any) (json.RawMessage, error) {
	t.Helper()
	inBytes, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	hostToPluginR, hostToPluginW := io.Pipe()
	pluginToHostR, pluginToHostW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- sdk.Serve(context.Background(), hostToPluginR, pluginToHostW, handlers)
		_ = pluginToHostW.Close()
	}()
	out, err := sdk.Exchange(context.Background(), pluginToHostR, hostToPluginW, action, testWireOpID, inBytes)
	_ = hostToPluginW.Close()
	_ = pluginToHostR.Close()
	serveErr := <-done
	if err == nil && serveErr != nil {
		t.Fatalf("serve failed after successful exchange: %v", serveErr)
	}
	return out, err
}

func TestN8nPublishedOrderProtocolScenarios(t *testing.T) {
	manifest := loadManifestForTest(t)
	checkAction := actionByID(t, manifest, "workflow.n8n.check-publication")
	dispatchAction := actionByID(t, manifest, "workflow.n8n.dispatch-order")
	lookupAction := actionByID(t, manifest, "workflow.n8n.lookup-order")

	scenarios := []string{
		"match",
		"drift",
		"redirect",
		"lost",
		"mismatched-execution",
		"wrong-operation",
		"wrong-amount",
		"duplicate-json",
		"extra-result-field",
	}

	for _, scenario := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			var sends, reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					if r.Header.Get("X-N8N-API-KEY") != "fixture-grant" || r.Header.Get("X-Aboard-Webhook-Key") != "" {
						t.Errorf("wrong API headers: api=%q hook=%q", r.Header.Get("X-N8N-API-KEY"), r.Header.Get("X-Aboard-Webhook-Key"))
					}
				}
				switch r.URL.Path {
				case "/n8n/api/v1/workflows/order":
					version := "v1"
					if scenario == "drift" {
						version = "v2"
					}
					fmt.Fprintf(w, `{"id":"order","active":true,"activeVersionId":%q,"createdAt":"2026-12-25T00:00:00Z","activeVersion":{"versionId":"v1","nodes":[{"type":"n8n-nodes-base.webhook","parameters":{"httpMethod":"POST","path":"review-v1"}},{"name":"Review"}]}}`, version)
				case "/n8n/webhook/review-v1":
					sends.Add(1)
					if r.Method != http.MethodPost || r.Header.Get("X-N8N-API-KEY") != "" {
						t.Error("wrong dispatch headers")
					}
					body, _ := io.ReadAll(r.Body)
					if string(body) != `{"operationId":"`+testOrderOpID+`","quantity":3,"unitPriceCents":1750,"discountCents":200}` {
						t.Errorf("wrong dispatch body: %s", body)
					}
					if scenario == "redirect" {
						http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
						return
					}
					if scenario == "lost" {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					fmt.Fprintf(w, `{"operationId":%q,"executionId":"51"}`, testOrderOpID)
				case "/n8n/api/v1/executions/51":
					reads.Add(1)
					if r.Method != http.MethodGet || r.URL.Query().Get("includeData") != "true" {
						t.Error("wrong lookup query")
					}
					workflow, op, amount := "order", testOrderOpID, "5050"
					extra := ""
					switch scenario {
					case "mismatched-execution":
						workflow = "other"
					case "wrong-operation":
						op = "another"
					case "wrong-amount":
						amount = "5051"
					case "duplicate-json":
						amount = `5050,"amountCents":5050`
					case "extra-result-field":
						extra = `,"unexpected":"leak"`
					}
					fmt.Fprintf(w, `{"id":"51","workflowId":%q,"status":"success","workflowVersionId":"v1","data":{"resultData":{"runData":{"Review":[{"data":{"main":[[{"json":{"operationId":%q,"amountCents":%s%s}}]]}}]}}}}`, workflow, op, amount, extra)
				default:
					t.Errorf("unexpected route: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			coords := map[string]any{
				"baseUrl":     server.URL + "/n8n",
				"workflowId":  "order",
				"versionId":   "v1",
				"webhookPath": "review-v1",
				"resultNode":  "Review",
				"apiKey":      "fixture-grant",
				"webhookKey":  "",
			}

			// 1. Check publication.
			checkRaw, err := exchangeAction(t, checkAction, coords)
			if err != nil {
				t.Fatalf("check-publication error: %v", err)
			}
			var checkOut checkPublicationOutput
			if err := sdk.DecodeStrict(checkRaw, &checkOut); err != nil {
				t.Fatal(err)
			}
			if scenario == "drift" {
				if checkOut.Outcome != "version_drift" || !checkOut.Active || checkOut.VersionMatched {
					t.Fatalf("unexpected drift check output: %+v", checkOut)
				}
			} else if checkOut.Outcome != "ok" || !checkOut.Active || !checkOut.VersionMatched {
				t.Fatalf("unexpected ok check output: %+v", checkOut)
			}

			// 2. Dispatch order.
			dispatchReq := map[string]any{
				"baseUrl":        coords["baseUrl"],
				"workflowId":     coords["workflowId"],
				"versionId":      coords["versionId"],
				"webhookPath":    coords["webhookPath"],
				"resultNode":     coords["resultNode"],
				"apiKey":         coords["apiKey"],
				"webhookKey":     coords["webhookKey"],
				"operationId":    testOrderOpID,
				"quantity":       3,
				"unitPriceCents": 1750,
				"discountCents":  200,
			}
			dispatchRaw, err := exchangeAction(t, dispatchAction, dispatchReq)
			if err != nil {
				t.Fatalf("dispatch-order error: %v", err)
			}
			var dispatchOut dispatchOrderOutput
			if err := sdk.DecodeStrict(dispatchRaw, &dispatchOut); err != nil {
				t.Fatal(err)
			}
			if scenario == "drift" {
				if dispatchOut.Outcome != "version_drift" || dispatchOut.ExecutionID != "" || sends.Load() != 0 {
					t.Fatalf("expected version_drift with 0 sends, got %+v sends=%d", dispatchOut, sends.Load())
				}
				return
			}
			if scenario == "redirect" || scenario == "lost" {
				if dispatchOut.Outcome != "unknown" || dispatchOut.ExecutionID != "" || sends.Load() != 1 || reads.Load() != 0 {
					t.Fatalf("expected unknown with 1 send, got %+v sends=%d reads=%d", dispatchOut, sends.Load(), reads.Load())
				}
				return
			}
			if dispatchOut.Outcome != "dispatched" || dispatchOut.ExecutionID != "51" {
				t.Fatalf("expected dispatched exec 51, got %+v", dispatchOut)
			}

			// 3. Lookup order twice (read-only).
			lookupReq := map[string]any{
				"baseUrl":        coords["baseUrl"],
				"workflowId":     coords["workflowId"],
				"versionId":      coords["versionId"],
				"webhookPath":    coords["webhookPath"],
				"resultNode":     coords["resultNode"],
				"apiKey":         coords["apiKey"],
				"webhookKey":     coords["webhookKey"],
				"operationId":    testOrderOpID,
				"executionId":    dispatchOut.ExecutionID,
				"quantity":       3,
				"unitPriceCents": 1750,
				"discountCents":  200,
			}
			for range 2 {
				lookupRaw, err := exchangeAction(t, lookupAction, lookupReq)
				if err != nil {
					t.Fatalf("lookup-order error: %v", err)
				}
				var lookupOut lookupOrderOutput
				if err := sdk.DecodeStrict(lookupRaw, &lookupOut); err != nil {
					t.Fatal(err)
				}
				if scenario == "match" {
					if lookupOut.Outcome != "ready" || lookupOut.OperationID != testOrderOpID || lookupOut.AmountCents != 5050 || lookupOut.FormattedAmount != "应付金额 50.50 元" {
						t.Fatalf("unexpected match lookup output: %+v", lookupOut)
					}
				} else if lookupOut.Outcome != "unknown" || lookupOut.AmountCents != 0 || lookupOut.FormattedAmount != "" {
					t.Fatalf("expected unknown lookup output for %s, got %+v", scenario, lookupOut)
				}
			}
			if sends.Load() != 1 || reads.Load() != 2 {
				t.Fatalf("lookup changed dispatch count: sends=%d reads=%d", sends.Load(), reads.Load())
			}
		})
	}
}

func TestN8nProtectedWebhookHeaderAndExecutionStatuses(t *testing.T) {
	manifest := loadManifestForTest(t)
	checkAction := actionByID(t, manifest, "workflow.n8n.check-publication")
	dispatchAction := actionByID(t, manifest, "workflow.n8n.dispatch-order")
	lookupAction := actionByID(t, manifest, "workflow.n8n.lookup-order")

	var currentStatus atomic.Value
	currentStatus.Store("running")
	var authMode atomic.Value
	authMode.Store("headerAuth")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/workflows/order":
			if r.Header.Get("X-N8N-API-KEY") != "api-secret" || r.Header.Get("X-Aboard-Webhook-Key") != "" {
				t.Errorf("API route header isolation violated")
			}
			fmt.Fprintf(w, `{"id":"order","active":true,"activeVersionId":"v1","activeVersion":{"versionId":"v1","nodes":[{"type":"n8n-nodes-base.webhook","parameters":{"httpMethod":"POST","path":"hook-1","authentication":%q}},{"name":"Review"}]}}`, authMode.Load().(string))
		case "/webhook/hook-1":
			if r.Header.Get("X-Aboard-Webhook-Key") != "hook-secret" || r.Header.Get("X-N8N-API-KEY") != "" {
				t.Errorf("Webhook route header isolation violated: api=%q hook=%q", r.Header.Get("X-N8N-API-KEY"), r.Header.Get("X-Aboard-Webhook-Key"))
			}
			fmt.Fprintf(w, `{"operationId":%q,"executionId":"exec-99"}`, testOrderOpID)
		case "/api/v1/executions/exec-99":
			if r.Header.Get("X-N8N-API-KEY") != "api-secret" || r.Header.Get("X-Aboard-Webhook-Key") != "" {
				t.Errorf("Execution route header isolation violated")
			}
			fmt.Fprintf(w, `{"id":"exec-99","workflowId":"order","status":%q,"workflowVersionId":"v1"}`, currentStatus.Load().(string))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	coords := map[string]any{
		"baseUrl":     server.URL,
		"workflowId":  "order",
		"versionId":   "v1",
		"webhookPath": "hook-1",
		"resultNode":  "Review",
		"apiKey":      "api-secret",
		"webhookKey":  "hook-secret",
	}

	// Protected webhook with headerAuth passes check and dispatch.
	raw, err := exchangeAction(t, dispatchAction, map[string]any{
		"baseUrl": coords["baseUrl"], "workflowId": "order", "versionId": "v1",
		"webhookPath": "hook-1", "resultNode": "Review", "apiKey": "api-secret", "webhookKey": "hook-secret",
		"operationId": testOrderOpID, "quantity": 1, "unitPriceCents": 500, "discountCents": 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	var disp dispatchOrderOutput
	_ = sdk.DecodeStrict(raw, &disp)
	if disp.Outcome != "dispatched" || disp.ExecutionID != "exec-99" {
		t.Fatalf("unexpected protected dispatch: %+v", disp)
	}

	// Protected webhookKey but upstream switched to auth=none -> version_drift.
	authMode.Store("none")
	raw, err = exchangeAction(t, checkAction, coords)
	if err != nil {
		t.Fatal(err)
	}
	var chk checkPublicationOutput
	_ = sdk.DecodeStrict(raw, &chk)
	if chk.Outcome != "version_drift" {
		t.Fatalf("expected version_drift when headerAuth missing, got %+v", chk)
	}

	// Status mapping: new/running/waiting -> pending; error/canceled/crashed -> failed; weird -> unknown.
	for _, tc := range []struct {
		status string
		want   string
	}{
		{"new", "pending"},
		{"running", "pending"},
		{"waiting", "pending"},
		{"error", "failed"},
		{"canceled", "failed"},
		{"crashed", "failed"},
		{"weird", "unknown"},
	} {
		currentStatus.Store(tc.status)
		raw, err := exchangeAction(t, lookupAction, map[string]any{
			"baseUrl": coords["baseUrl"], "workflowId": "order", "versionId": "v1",
			"webhookPath": "hook-1", "resultNode": "Review", "apiKey": "api-secret", "webhookKey": "hook-secret",
			"operationId": testOrderOpID, "executionId": "exec-99",
			"quantity": 1, "unitPriceCents": 500, "discountCents": 0,
		})
		if err != nil {
			t.Fatalf("status %s error: %v", tc.status, err)
		}
		var out lookupOrderOutput
		_ = sdk.DecodeStrict(raw, &out)
		if out.Outcome != tc.want {
			t.Fatalf("status %s got %q want %q", tc.status, out.Outcome, tc.want)
		}
	}
}

func TestN8nRejectsUnapprovedCoordinatesAndInvalidOrders(t *testing.T) {
	manifest := loadManifestForTest(t)
	checkAction := actionByID(t, manifest, "workflow.n8n.check-publication")
	dispatchAction := actionByID(t, manifest, "workflow.n8n.dispatch-order")
	lookupAction := actionByID(t, manifest, "workflow.n8n.lookup-order")

	// Rejected BaseURL coordinates.
	badURLs := []string{
		"https://admin:login@example.test",
		"https://example.test?",
		"https://example.test?a=1",
		"https://example.test#frag",
		"https://example.test/a/../b",
		"https://example.test/a%2fb",
		"https://example.test/a//b",
		"http://example.test",
		"http://localhost:5678",
		"http://0.0.0.0:5678",
		"http://169.254.169.254",
		"http://10.0.0.1:5678",
		"file:///tmp/demo",
		"https://example.test/path with space",
		"https://example.test/\r\n",
	}
	for _, bad := range badURLs {
		if _, err := exchangeAction(t, checkAction, map[string]any{
			"baseUrl":     bad,
			"workflowId":  "order",
			"versionId":   "v1",
			"webhookPath": "review-v1",
			"resultNode":  "Review",
			"apiKey":      "fixture-grant",
			"webhookKey":  "webhook-secret",
		}); !errors.Is(err, sdk.ErrRejected) {
			t.Fatalf("expected reject for bad baseUrl %q, got %v", bad, err)
		}
	}

	// Non-loopback HTTPS with empty webhookKey MUST be rejected (matching Host ConfigureExternalOrder).
	if _, err := exchangeAction(t, checkAction, map[string]any{
		"baseUrl":     "https://n8n.example.test",
		"workflowId":  "order",
		"versionId":   "v1",
		"webhookPath": "review-v1",
		"resultNode":  "Review",
		"apiKey":      "fixture-grant",
		"webhookKey":  "",
	}); !errors.Is(err, sdk.ErrRejected) {
		t.Fatalf("expected reject for non-loopback empty webhookKey, got %v", err)
	}

	// apiKey == webhookKey, empty apiKey, CRLF in apiKey, >4096 apiKey (via direct NewProtectedN8n).
	if _, err := NewProtectedN8n(N8nPublication{"http://127.0.0.1:5678", "order", "v1", "review-v1", "Review"}, strings.Repeat("x", 4097), ""); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for >4096 apiKey, got %v", err)
	}
	for _, tc := range []struct {
		name       string
		apiKey     string
		webhookKey string
		wf         string
		ver        string
		hook       string
		node       string
	}{
		{"equal-keys", "same-key", "same-key", "order", "v1", "hook", "Review"},
		{"empty-apikey", "", "hook-key", "order", "v1", "hook", "Review"},
		{"crlf-apikey", "key\r\nX-Inject: 1", "hook-key", "order", "v1", "hook", "Review"},
		{"crlf-webhook", "api-key", "hook\nkey", "order", "v1", "hook", "Review"},
		{"whitespace-webhook", "api-key", "   ", "order", "v1", "hook", "Review"},
		{"bad-workflowId", "api-key", "hook-key", "../order", "v1", "hook", "Review"},
		{"bad-versionId", "api-key", "hook-key", "order", "v1/2", "hook", "Review"},
		{"bad-webhookPath", "api-key", "hook-key", "order", "v1", "hook?x=1", "Review"},
		{"empty-resultNode", "api-key", "hook-key", "order", "v1", "hook", "   "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := exchangeAction(t, checkAction, map[string]any{
				"baseUrl":     "http://127.0.0.1:5678",
				"workflowId":  tc.wf,
				"versionId":   tc.ver,
				"webhookPath": tc.hook,
				"resultNode":  tc.node,
				"apiKey":      tc.apiKey,
				"webhookKey":  tc.webhookKey,
			}); !errors.Is(err, sdk.ErrRejected) {
				t.Fatalf("%s expected sdk.ErrRejected, got %v", tc.name, err)
			}
		})
	}

	// Invalid OrderInput / operationId / executionId must be rejected before any HTTP call.
	for _, tc := range []struct {
		name     string
		op       string
		qty      int64
		price    int64
		discount int64
	}{
		{"uppercase-op", strings.ToUpper(testOrderOpID), 1, 100, 0},
		{"non-uuid-op", "not-a-uuid", 1, 100, 0},
		{"zero-qty", testOrderOpID, 0, 100, 0},
		{"over-qty", testOrderOpID, 10001, 100, 0},
		{"zero-price", testOrderOpID, 1, 0, 0},
		{"over-price", testOrderOpID, 1, 100000001, 0},
		{"neg-discount", testOrderOpID, 1, 100, -1},
		{"over-discount", testOrderOpID, 2, 100, 201},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := exchangeAction(t, dispatchAction, map[string]any{
				"baseUrl":        "http://127.0.0.1:5678",
				"workflowId":     "order",
				"versionId":      "v1",
				"webhookPath":    "review-v1",
				"resultNode":     "Review",
				"apiKey":         "fixture-grant",
				"webhookKey":     "",
				"operationId":    tc.op,
				"quantity":       tc.qty,
				"unitPriceCents": tc.price,
				"discountCents":  tc.discount,
			}); !errors.Is(err, sdk.ErrRejected) {
				t.Fatalf("%s expected sdk.ErrRejected, got %v", tc.name, err)
			}
		})
	}

	if _, err := exchangeAction(t, lookupAction, map[string]any{
		"baseUrl":        "http://127.0.0.1:5678",
		"workflowId":     "order",
		"versionId":      "v1",
		"webhookPath":    "review-v1",
		"resultNode":     "Review",
		"apiKey":         "fixture-grant",
		"webhookKey":     "",
		"operationId":    testOrderOpID,
		"executionId":    "../bad",
		"quantity":       1,
		"unitPriceCents": 100,
		"discountCents":  0,
	}); !errors.Is(err, sdk.ErrRejected) {
		t.Fatalf("expected sdk.ErrRejected for bad executionId, got %v", err)
	}
}

func TestN8nBoundedJSONGuardsZeroCentFormattingAndIPv6Loopback(t *testing.T) {
	// IPv6 literal loopback is accepted without webhookKey.
	if _, err := NewProtectedN8n(N8nPublication{"http://[::1]:5678/n8n", "order", "v1", "hook", "Review"}, "api-key", ""); err != nil {
		t.Fatalf("expected IPv6 literal loopback to be accepted, got %v", err)
	}

	// validateBoundedJSON rejects BOM, NUL, unpaired surrogate, oversize, duplicate keys, and unknown root keys.
	if err := validateBoundedJSON([]byte("\xef\xbb\xbf{}"), 64, nil); err == nil {
		t.Fatal("expected BOM to be rejected")
	}
	if err := validateBoundedJSON([]byte(`{"a":"\u0000"}`), 64, nil); err == nil {
		t.Fatal("expected NUL escape to be rejected")
	}
	if err := validateBoundedJSON([]byte(`{"a":"\ud800"}`), 64, nil); err == nil {
		t.Fatal("expected unpaired high surrogate to be rejected")
	}
	if err := validateBoundedJSON([]byte(`{"a":"`+strings.Repeat("x", 65)+`"}`), 64, nil); err == nil {
		t.Fatal("expected oversize JSON to be rejected")
	}
	if err := validateBoundedJSON([]byte(`{"operationId":"x","amountCents":1,"extra":true}`), 4096, func(k string) bool { return k == "operationId" || k == "amountCents" }); err == nil {
		t.Fatal("expected disallowed root key to be rejected")
	}

	// Oversized webhook reply (>64 KiB) returns unknown, and zero/sub-yuan amount formatting stays exact.
	manifest := loadManifestForTest(t)
	dispatchAction := actionByID(t, manifest, "workflow.n8n.dispatch-order")
	lookupAction := actionByID(t, manifest, "workflow.n8n.lookup-order")

	var mode atomic.Value
	mode.Store("oversize-webhook")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/workflows/order":
			fmt.Fprint(w, `{"id":"order","active":true,"activeVersionId":"v1","activeVersion":{"versionId":"v1","nodes":[{"type":"n8n-nodes-base.webhook","parameters":{"httpMethod":"POST","path":"hook"}},{"name":"Review"}]}}`)
		case "/webhook/hook":
			fmt.Fprintf(w, `{"operationId":%q,"executionId":"51","pad":%q}`, testOrderOpID, strings.Repeat("a", 70000))
		case "/api/v1/executions/51":
			amt := "0"
			if mode.Load().(string) == "five-cents" {
				amt = "5"
			}
			fmt.Fprintf(w, `{"id":"51","workflowId":"order","status":"success","workflowVersionId":"v1","data":{"resultData":{"runData":{"Review":[{"data":{"main":[[{"json":{"operationId":%q,"amountCents":%s}}]]}}]}}}}`, testOrderOpID, amt)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	raw, err := exchangeAction(t, dispatchAction, map[string]any{
		"baseUrl": server.URL, "workflowId": "order", "versionId": "v1",
		"webhookPath": "hook", "resultNode": "Review", "apiKey": "api-secret", "webhookKey": "",
		"operationId": testOrderOpID, "quantity": 1, "unitPriceCents": 100, "discountCents": 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	var disp dispatchOrderOutput
	_ = sdk.DecodeStrict(raw, &disp)
	if disp.Outcome != "unknown" || disp.ExecutionID != "" {
		t.Fatalf("expected oversized webhook response to yield unknown, got %+v", disp)
	}

	// Zero-cent formatting ("应付金额 0.00 元").
	raw, err = exchangeAction(t, lookupAction, map[string]any{
		"baseUrl": server.URL, "workflowId": "order", "versionId": "v1",
		"webhookPath": "hook", "resultNode": "Review", "apiKey": "api-secret", "webhookKey": "",
		"operationId": testOrderOpID, "executionId": "51",
		"quantity": 1, "unitPriceCents": 100, "discountCents": 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	var lout lookupOrderOutput
	_ = sdk.DecodeStrict(raw, &lout)
	if lout.Outcome != "ready" || lout.AmountCents != 0 || lout.FormattedAmount != "应付金额 0.00 元" {
		t.Fatalf("unexpected zero-cent lookup: %+v", lout)
	}

	// Five-cent formatting ("应付金额 0.05 元").
	mode.Store("five-cents")
	raw, err = exchangeAction(t, lookupAction, map[string]any{
		"baseUrl": server.URL, "workflowId": "order", "versionId": "v1",
		"webhookPath": "hook", "resultNode": "Review", "apiKey": "api-secret", "webhookKey": "",
		"operationId": testOrderOpID, "executionId": "51",
		"quantity": 1, "unitPriceCents": 5, "discountCents": 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = sdk.DecodeStrict(raw, &lout)
	if lout.Outcome != "ready" || lout.AmountCents != 5 || lout.FormattedAmount != "应付金额 0.05 元" {
		t.Fatalf("unexpected five-cent lookup: %+v", lout)
	}
}
