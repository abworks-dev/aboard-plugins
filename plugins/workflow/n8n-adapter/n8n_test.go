package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/testkit"
)

const (
	testN8nAPIKey  = "n8n_api_fixture_secret_9911"
	testN8nHookKey = "n8n_hook_fixture_secret_8822"
	testIdemKey    = "idem-759507c9-f40a-4fc7-b05a"
)

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

type syntheticServer struct {
	URL    string
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newSyntheticServer(t *testing.T, h http.Handler) *syntheticServer {
	t.Helper()
	s := &syntheticServer{
		URL:    "http://127.0.0.1:18081",
		conns:  make(chan net.Conn, 16),
		closed: make(chan struct{}),
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(s) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = s.Close()
	})
	return s
}

func (s *syntheticServer) Accept() (net.Conn, error) {
	select {
	case c := <-s.conns:
		return c, nil
	case <-s.closed:
		return nil, net.ErrClosed
	}
}

func (s *syntheticServer) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func (s *syntheticServer) Addr() net.Addr { return pipeAddr("127.0.0.1:18081") }

func (s *syntheticServer) dialRaw(ctx context.Context, _, _ string) (net.Conn, error) {
	c1, c2 := net.Pipe()
	select {
	case s.conns <- c2:
		return c1, nil
	case <-s.closed:
		_ = c1.Close()
		_ = c2.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = c1.Close()
		_ = c2.Close()
		return nil, ctx.Err()
	}
}

func newTestN8nProvider(srv *syntheticServer) *n8nProvider {
	p := newN8nProvider()
	if srv != nil {
		p.dialRaw = srv.dialRaw
	}
	return p
}

func TestN8nManifestAndComplianceSuite(t *testing.T) {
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
		t.Fatalf("manifest.json validation failed: %v", err)
	}
	if !m.AllowsNetwork() || len(m.Actions) != 0 || len(m.Domains) != 1 || m.EffectiveMaxFrameBytes() != maxAdapterFrameBytes {
		t.Fatalf("unexpected manifest structure: %+v", m)
	}
	dom := m.Domains[0]
	if dom.ID != wp.DomainID || dom.Contract != wp.Contract || dom.EffectiveScope() != sdk.ScopeWorkspace {
		t.Fatalf("unexpected workflow.provider domain: %+v", dom)
	}

	server := newSyntheticServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/workflows":
			io.WriteString(w, `{"data":[{"id":"wf-1","name":"Triage","active":true,"activeVersionId":"ver-1","updatedAt":"2026-12-30T10:00:00Z"}],"nextCursor":null}`)
		case "GET /api/v1/workflows/wf-1":
			io.WriteString(w, `{"id":"wf-1","name":"Triage","active":true,"activeVersionId":"ver-1","activeVersion":{"versionId":"ver-1","nodes":[{"name":"Hook","type":"n8n-nodes-base.webhook","parameters":{"httpMethod":"POST","path":"triage","authentication":"headerAuth"}}]}}`)
		case "POST /webhook/triage":
			io.WriteString(w, `{"executionId":"exec-1","accepted":true}`)
		case "GET /api/v1/executions/exec-1":
			io.WriteString(w, `{"id":"exec-1","workflowId":"wf-1","workflowVersionId":"ver-1","status":"running","finished":false,"startedAt":"2026-12-30T10:00:00Z"}`)
		case "GET /api/v1/executions":
			io.WriteString(w, `{"data":[{"id":"exec-1","workflowId":"wf-1","status":"running","startedAt":"2026-12-30T10:00:00Z"}],"nextCursor":null}`)
		case "POST /api/v1/executions/exec-1/cancel":
			io.WriteString(w, `{"id":"exec-1","status":"canceled"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	ambiguousSrv := newSyntheticServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/workflows/wf-1":
			io.WriteString(w, `{"id":"wf-1","name":"Triage","active":true,"activeVersionId":"ver-1","activeVersion":{"versionId":"ver-1","nodes":[{"name":"Hook","type":"n8n-nodes-base.webhook","parameters":{"httpMethod":"POST","path":"triage","authentication":"headerAuth"}}]}}`)
		case "/webhook/triage":
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `{"message":"gateway failed with `+testN8nHookKey+`"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	validCfg, _ := json.Marshal(n8nConfig{BaseURL: server.URL, AllowLoopbackHTTP: true})
	invalidCfg, _ := json.Marshal(n8nConfig{BaseURL: "https://n8n.example.com/api/v1", AllowLoopbackHTTP: false})

	testkit.RunComplianceSuite(t, newTestN8nProvider(server), testkit.ComplianceOptions{
		ValidConfig:               validCfg,
		InvalidConfig:             invalidCfg,
		SecretKeys:                []string{"apiKey", "webhookKey"},
		Secrets:                   map[string]string{"apiKey": testN8nAPIKey, "webhookKey": testN8nHookKey},
		WorkflowRef:               "wf-1",
		Inputs:                    json.RawMessage(`{"ticket":"T-1"}`),
		Dispatch:                  wp.DispatchAsync,
		TriggerPath:               "triage",
		HTTPMethod:                "POST",
		AmbiguousStartRunProvider: newTestN8nProvider(ambiguousSrv),
		ExchangeOptions:           wp.ExchangeOptions{MaxFrameBytes: maxAdapterFrameBytes},
	})
}

func TestN8nFullLifecycleGetWorkflowInputSchemaTriggerGetAndCancel(t *testing.T) {
	var triggerCount atomic.Int32
	var cancelCount atomic.Int32
	var receivedBody atomic.Value
	var receivedCorr atomic.Value
	var receivedIdem atomic.Value

	server := newSyntheticServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /n8n/api/v1/workflows":
			if r.Header.Get("X-N8N-API-KEY") != testN8nAPIKey || r.Header.Get("X-Aboard-Webhook-Key") != "" {
				t.Errorf("API route header isolation violated")
			}
			io.WriteString(w, `{"data":[{"id":"wf-triage-42","name":"Customer Escalation Router","active":true,"activeVersionId":"ver-2026-12"}],"nextCursor":null}`)
		case "GET /n8n/api/v1/workflows/wf-triage-42":
			if r.Header.Get("X-N8N-API-KEY") != testN8nAPIKey || r.Header.Get("X-Aboard-Webhook-Key") != "" {
				t.Errorf("API route header isolation violated")
			}
			io.WriteString(w, `{
				"id":"wf-triage-42",
				"name":"Customer Escalation Router",
				"active":true,
				"activeVersionId":"ver-2026-12",
				"updatedAt":"2026-12-30T10:00:00Z",
				"activeVersion":{
					"versionId":"ver-2026-12",
					"nodes":[
						{"name":"Intake Hook","type":"n8n-nodes-base.webhook","parameters":{"httpMethod":"POST","path":"v1/triage-intake","authentication":"headerAuth"}},
						{"name":"Disabled Hook","type":"n8n-nodes-base.webhook","disabled":true,"parameters":{"httpMethod":"POST","path":"old-hook","authentication":"none"}},
						{"name":"Enrich CRM","type":"n8n-nodes-base.httpRequest","parameters":{}},
						{"name":"Summarize","type":"@n8n/n8n-nodes-langchain.agent","parameters":{}}
					]
				}
			}`)
		case "POST /n8n/webhook/v1/triage-intake":
			triggerCount.Add(1)
			if r.Header.Get("X-Aboard-Webhook-Key") != testN8nHookKey || r.Header.Get("X-N8N-API-KEY") != "" {
				t.Errorf("Webhook route header isolation violated")
			}
			receivedCorr.Store(r.Header.Get("X-Correlation-Id"))
			receivedIdem.Store(r.Header.Get("Idempotency-Key"))
			body, _ := io.ReadAll(r.Body)
			receivedBody.Store(string(body))
			io.WriteString(w, `{"executionId":"exec-8801","accepted":true,"headers":{"x-aboard-webhook-key":"`+testN8nHookKey+`","authorization":"Bearer leak_99999999"},"routing":{"queue":"tier-2"}}`)
		case "GET /n8n/api/v1/executions/exec-8801":
			if r.URL.Query().Get("includeData") != "true" {
				t.Errorf("expected includeData=true")
			}
			if r.Header.Get("X-N8N-API-KEY") != testN8nAPIKey || r.Header.Get("X-Aboard-Webhook-Key") != "" {
				t.Errorf("Execution route header isolation violated")
			}
			io.WriteString(w, `{
				"id":"exec-8801",
				"workflowId":"wf-triage-42",
				"workflowVersionId":"ver-2026-12",
				"status":"success",
				"finished":true,
				"startedAt":"2026-12-30T10:00:00Z",
				"stoppedAt":"2026-12-30T10:00:04Z",
				"data":{
					"resultData":{
						"lastNodeExecuted":"Summarize",
						"runData":{
							"Intake Hook":[{
								"executionStatus":"success",
								"data":{"main":[[{"json":{"headers":{"x-aboard-webhook-key":"`+testN8nHookKey+`","cookie":"session=secret_cookie"},"body":{"ticketId":"TCK-901"}}}]]}
							}],
							"Summarize":[{
								"executionStatus":"success",
								"data":{"main":[[{"json":{"ticketId":"TCK-901","severity":"P1","headers":{"x-aboard-webhook-key":"`+testN8nHookKey+`","authorization":"Bearer leaked_tok_8888"},"requestHeaders":{"x-n8n-api-key":"`+testN8nAPIKey+`"}}}]]}
							}]
						}
					}
				}
			}`)
		case "POST /n8n/api/v1/executions/exec-8801/cancel":
			cancelCount.Add(1)
			if r.Header.Get("X-N8N-API-KEY") != testN8nAPIKey || r.Header.Get("X-Aboard-Webhook-Key") != "" {
				t.Errorf("Cancel route header isolation violated")
			}
			io.WriteString(w, `{"id":"exec-8801","status":"canceled"}`)
		default:
			http.NotFound(w, r)
		}
	}))

	p := newTestN8nProvider(server)
	cfg, _ := json.Marshal(n8nConfig{BaseURL: server.URL + "/n8n", AllowLoopbackHTTP: true})
	secrets := map[string]string{"apiKey": testN8nAPIKey, "webhookKey": testN8nHookKey}
	opts := wp.ExchangeOptions{MaxFrameBytes: maxAdapterFrameBytes, SecretValues: secrets}

	// 1. TestConnection.
	tc, hErr, sErr := testkit.TestConnection(t.Context(), p, testkit.SampleTestConnectionRequest(cfg, secrets), opts)
	if hErr != nil || sErr != nil || !tc.OK {
		t.Fatalf("TestConnection failed: tc=%+v h=%v s=%v", tc, hErr, sErr)
	}

	// 2. GetWorkflow with versionPin match.
	wf, hErr, sErr := testkit.GetWorkflow(t.Context(), p, testkit.SampleGetWorkflowRequest(cfg, secrets, "wf-triage-42", "ver-2026-12"), opts)
	if hErr != nil || sErr != nil || !wf.VersionMatched || wf.NodeCount != 4 || len(wf.Triggers) != 1 || wf.Triggers[0].Path != "v1/triage-intake" {
		t.Fatalf("unexpected GetWorkflow: wf=%+v h=%v s=%v", wf, hErr, sErr)
	}

	// 3. GetInputSchema exposes freeform mode, webhook triggers, and allowlisted header hints.
	schemaRes, hErr, sErr := testkit.GetInputSchema(t.Context(), p, testkit.SampleGetInputSchemaRequest(cfg, secrets, "wf-triage-42"), opts)
	if hErr != nil || sErr != nil || schemaRes.Mode != wp.InputSchemaFreeform || schemaRes.FreeformHint == nil ||
		len(schemaRes.FreeformHint.Triggers) != 1 || len(schemaRes.FreeformHint.AllowedHeaders) == 0 {
		t.Fatalf("unexpected GetInputSchema: res=%+v h=%v s=%v", schemaRes, hErr, sErr)
	}

	// 4. StartRun triggers webhook, propagates Idempotency-Key & allowlisted headers, strips echoed webhook headers.
	startReq := testkit.SampleStartRunRequest(cfg, secrets, "wf-triage-42", wp.DispatchAsync, json.RawMessage(`{"customer":{"id":"cust-77"},"ticketId":"TCK-901"}`))
	startReq.VersionPin = "ver-2026-12"
	startReq.IdempotencyKey = testIdemKey
	startReq.TriggerPath = "v1/triage-intake"
	startReq.HTTPMethod = "POST"
	startReq.Headers = []wp.HeaderKV{{Name: "X-Correlation-Id", Value: "corr-9988"}}

	trig, hErr, sErr := testkit.StartRun(t.Context(), p, startReq, opts)
	if hErr != nil || sErr != nil {
		t.Fatalf("StartRun failed: h=%v s=%v", hErr, sErr)
	}
	if trig.Status != wp.StatusQueued || trig.ExternalRunID != "exec-8801" || triggerCount.Load() != 1 {
		t.Fatalf("unexpected StartRun receipt: %+v sends=%d", trig, triggerCount.Load())
	}
	if receivedCorr.Load().(string) != "corr-9988" || receivedIdem.Load().(string) != testIdemKey {
		t.Fatalf("missing propagated headers: corr=%v idem=%v", receivedCorr.Load(), receivedIdem.Load())
	}
	if strings.Contains(string(trig.Outputs), testN8nHookKey) || strings.Contains(string(trig.Outputs), "leak_99999999") || strings.Contains(string(trig.Outputs), "headers") {
		t.Fatalf("sensitive headers leaked in StartRun outputs: %s", string(trig.Outputs))
	}

	// 5. GetRun strips sensitive webhook headers inside adapter and returns clean outputs + stepEvents + metrics.
	got, hErr, sErr := testkit.GetRun(t.Context(), p, testkit.SampleGetRunRequest(cfg, secrets, "exec-8801", "wf-triage-42"), opts)
	if hErr != nil || sErr != nil {
		t.Fatalf("GetRun failed: h=%v s=%v", hErr, sErr)
	}
	if got.Status != wp.StatusSucceeded || got.Metrics == nil || got.Metrics.DurationMS != 4000 || len(got.StepEvents) != 2 {
		t.Fatalf("unexpected GetRun receipt: %+v", got)
	}
	rawOut := string(got.Outputs)
	for _, forbidden := range []string{testN8nHookKey, testN8nAPIKey, "leaked_tok_8888", "secret_cookie", `"headers"`, `"requestHeaders"`} {
		if strings.Contains(rawOut, forbidden) {
			t.Fatalf("sensitive header/secret %q leaked in GetRun outputs: %s", forbidden, rawOut)
		}
	}
	if !strings.Contains(rawOut, `"ticketId":"TCK-901"`) || !strings.Contains(rawOut, `"severity":"P1"`) {
		t.Fatalf("business output fields missing from GetRun: %s", rawOut)
	}

	// 6. CancelRun cancels active execution via POST /api/v1/executions/{id}/cancel.
	cancelRes, hErr, sErr := testkit.CancelRun(t.Context(), p, testkit.SampleCancelRunRequest(cfg, secrets, "exec-8801", ""), opts)
	if hErr != nil || sErr != nil || !cancelRes.Canceled || cancelRes.Status != wp.StatusCanceled || cancelCount.Load() != 1 {
		t.Fatalf("unexpected CancelRun: res=%+v h=%v s=%v count=%d", cancelRes, hErr, sErr, cancelCount.Load())
	}
}

func TestN8nStatusMappingCanceledTopLevelErrorAndCancelC07Guard(t *testing.T) {
	var statusMode atomic.Value
	statusMode.Store("error")
	var cancelMode atomic.Value
	cancelMode.Store("ok")

	server := newSyntheticServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/executions/e-1":
			st := statusMode.Load().(string)
			fmt.Fprintf(w, `{"id":"e-1","workflowId":"wf-1","workflowVersionId":"v1","status":%q,"finished":true,"data":{"resultData":{"error":{"name":"AuthError","message":"failed with apiKey=%s Bearer tok_secret_999999"}}}}`, st, testN8nAPIKey)
		case "/api/v1/executions/e-1/cancel":
			switch cancelMode.Load().(string) {
			case "503":
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprintf(w, `{"message":"boom %s"}`, testN8nAPIKey)
			case "redirect":
				http.Redirect(w, r, "https://evil.example", http.StatusTemporaryRedirect)
			case "conflict":
				io.WriteString(w, `{"id":"e-other","status":"canceled"}`)
			case "unconfirmed":
				io.WriteString(w, `{"id":"e-1","status":"running"}`)
			case "already_done":
				io.WriteString(w, `{"id":"e-1","status":"success"}`)
			case "not_found":
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"message":"missing"}`)
			default:
				io.WriteString(w, `{"id":"e-1","status":"canceled"}`)
			}
		}
	}))

	p := newTestN8nProvider(server)
	cfg, _ := json.Marshal(n8nConfig{BaseURL: server.URL, AllowLoopbackHTTP: true})
	secrets := map[string]string{"apiKey": testN8nAPIKey}
	opts := wp.ExchangeOptions{MaxFrameBytes: maxAdapterFrameBytes, SecretValues: secrets}

	// Verify exact canonical 7-state mapping — specifically n8n "canceled" -> wp.StatusCanceled!
	for _, tc := range []struct {
		n8nStatus string
		want      wp.RunStatus
	}{
		{"new", wp.StatusQueued},
		{"running", wp.StatusRunning},
		{"waiting", wp.StatusWaitingInput},
		{"success", wp.StatusSucceeded},
		{"canceled", wp.StatusCanceled},
		{"error", wp.StatusFailed},
		{"crashed", wp.StatusFailed},
		{"mystery", wp.StatusUnknown},
	} {
		statusMode.Store(tc.n8nStatus)
		got, hErr, sErr := testkit.GetRun(t.Context(), p, testkit.SampleGetRunRequest(cfg, secrets, "e-1", "wf-1"), opts)
		if hErr != nil || sErr != nil {
			t.Fatalf("status=%s wire error: h=%v s=%v", tc.n8nStatus, hErr, sErr)
		}
		if got.Status != tc.want {
			t.Fatalf("status=%s got %q want %q", tc.n8nStatus, got.Status, tc.want)
		}
		if tc.want == wp.StatusFailed && got.ErrorSummary == "" {
			t.Fatalf("status=%s missing top-level errorSummary", tc.n8nStatus)
		}
		if strings.Contains(got.ErrorSummary, testN8nAPIKey) || strings.Contains(got.ErrorSummary, "tok_secret_999999") {
			t.Fatalf("secret leaked in top-level errorSummary: %q", got.ErrorSummary)
		}
	}

	// Verify CancelRun C-07 unknown guard on ambiguous outcomes.
	for _, tc := range []struct {
		mode         string
		wantStatus   wp.RunStatus
		wantCanceled bool
	}{
		{"503", wp.StatusUnknown, false},
		{"redirect", wp.StatusUnknown, false},
		{"conflict", wp.StatusUnknown, false},
		{"unconfirmed", wp.StatusUnknown, false},
		{"already_done", wp.StatusSucceeded, false},
		{"not_found", wp.StatusFailed, false},
		{"ok", wp.StatusCanceled, true},
	} {
		cancelMode.Store(tc.mode)
		res, hErr, sErr := testkit.CancelRun(t.Context(), p, testkit.SampleCancelRunRequest(cfg, secrets, "e-1", ""), opts)
		if hErr != nil || sErr != nil {
			t.Fatalf("cancel(%s) wire error: h=%v s=%v", tc.mode, hErr, sErr)
		}
		if res.Status != tc.wantStatus || res.Canceled != tc.wantCanceled || res.Retryable {
			t.Fatalf("cancel(%s): got status=%s canceled=%v retryable=%v", tc.mode, res.Status, res.Canceled, res.Retryable)
		}
		if strings.Contains(res.ErrorSummary, testN8nAPIKey) {
			t.Fatalf("cancel(%s) leaked secret: %q", tc.mode, res.ErrorSummary)
		}
	}
}

func TestN8nC07UnknownVersionDriftAndSecretRedaction(t *testing.T) {
	scenarios := []struct {
		name       string
		wantStatus wp.RunStatus
		wantCode   string
		wantSends  int32
	}{
		{"version-drift", wp.StatusFailed, wp.CodeVersionDrift, 0},
		{"redirect-307", wp.StatusUnknown, wp.CodeUnavailable, 1},
		{"server-503", wp.StatusUnknown, wp.CodeUnavailable, 1},
		{"rate-limit-429", wp.StatusUnknown, wp.CodeRateLimited, 1},
		{"bad-request-400", wp.StatusFailed, wp.CodeInvalidInput, 1},
		{"duplicate-json-reply", wp.StatusUnknown, wp.CodeUnavailable, 1},
		{"oversized-reply", wp.StatusUnknown, wp.CodeUnavailable, 1},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			var sends atomic.Int32
			srv := newSyntheticServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/workflows/wf-1":
					ver := "v1"
					if sc.name == "version-drift" {
						ver = "v2"
					}
					fmt.Fprintf(w, `{"id":"wf-1","name":"Flow","active":true,"activeVersionId":%q,"activeVersion":{"versionId":%q,"nodes":[{"name":"Hook","type":"n8n-nodes-base.webhook","parameters":{"httpMethod":"POST","path":"run-hook","authentication":"headerAuth"}}]}}`, ver, ver)
				case "/webhook/run-hook":
					sends.Add(1)
					switch sc.name {
					case "redirect-307":
						http.Redirect(w, r, "https://evil.example/steal", http.StatusTemporaryRedirect)
					case "server-503":
						w.WriteHeader(http.StatusServiceUnavailable)
						fmt.Fprintf(w, `{"message":"upstream failed with %s and %s"}`, testN8nAPIKey, testN8nHookKey)
					case "rate-limit-429":
						w.WriteHeader(http.StatusTooManyRequests)
						io.WriteString(w, `{"message":"rate limited"}`)
					case "bad-request-400":
						w.WriteHeader(http.StatusBadRequest)
						fmt.Fprintf(w, `{"message":"bad input Bearer secret_tok_12345678 and %s"}`, testN8nHookKey)
					case "duplicate-json-reply":
						w.Header().Set("Content-Type", "application/json")
						io.WriteString(w, `{"executionId":"1","executionId":"2"}`)
					case "oversized-reply":
						w.Header().Set("Content-Type", "application/json")
						fmt.Fprintf(w, `{"executionId":"1","pad":%q}`, strings.Repeat("a", maxWebhookResponseBytes+64))
					}
				}
			}))

			cfg, _ := json.Marshal(n8nConfig{BaseURL: srv.URL, AllowLoopbackHTTP: true})
			secrets := map[string]string{"apiKey": testN8nAPIKey, "webhookKey": testN8nHookKey}
			req := testkit.SampleStartRunRequest(cfg, secrets, "wf-1", wp.DispatchAsync, json.RawMessage(`{"hello":"world"}`))
			req.VersionPin = "v1"
			req.TriggerPath = "run-hook"
			req.IdempotencyKey = testIdemKey

			res, hErr, sErr := testkit.StartRun(t.Context(), newTestN8nProvider(srv), req, wp.ExchangeOptions{MaxFrameBytes: maxAdapterFrameBytes, SecretValues: secrets})
			if hErr != nil || sErr != nil {
				t.Fatalf("unexpected wire error: h=%v s=%v", hErr, sErr)
			}
			if res.Status != sc.wantStatus || res.ErrorCode != sc.wantCode || sends.Load() != sc.wantSends || res.Retryable {
				t.Fatalf("%s: got status=%s code=%s sends=%d retryable=%v", sc.name, res.Status, res.ErrorCode, sends.Load(), res.Retryable)
			}
			for _, leaked := range []string{testN8nAPIKey, testN8nHookKey, "secret_tok_12345678"} {
				if strings.Contains(res.ErrorSummary, leaked) {
					t.Fatalf("secret %q leaked in errorSummary: %q", leaked, res.ErrorSummary)
				}
			}
		})
	}
}

func TestN8nOfflineValidationSSRFAndHeaderAllowlist(t *testing.T) {
	p := newN8nProvider()
	secrets := map[string]string{"apiKey": testN8nAPIKey, "webhookKey": testN8nHookKey}

	// 1. Offline ValidateConnection enforces apiKey != webhookKey and rejects /api/v1 suffix.
	sameSecrets := map[string]string{"apiKey": testN8nAPIKey, "webhookKey": testN8nAPIKey}
	validPubCfg, _ := json.Marshal(n8nConfig{BaseURL: "https://n8n.example.org"})
	valSame, hErr, sErr := testkit.ValidateConnection(t.Context(), p, testkit.SampleValidateConnectionRequest(validPubCfg, []string{"apiKey", "webhookKey"}, sameSecrets), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || valSame.Valid {
		t.Fatalf("expected apiKey == webhookKey to fail offline validation: val=%+v h=%v s=%v", valSame, hErr, sErr)
	}

	apiSuffixCfg, _ := json.Marshal(n8nConfig{BaseURL: "https://n8n.example.org/api/v1"})
	valSuffix, hErr, sErr := testkit.ValidateConnection(t.Context(), p, testkit.SampleValidateConnectionRequest(apiSuffixCfg, []string{"apiKey", "webhookKey"}, secrets), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || valSuffix.Valid {
		t.Fatalf("expected /api/v1 suffix to fail offline validation: val=%+v h=%v s=%v", valSuffix, hErr, sErr)
	}

	// 2. SSRF URLs blocked offline & at egress layer.
	for _, tc := range []struct {
		url           string
		allowLoopback bool
	}{
		{"https://169.254.169.254", true},
		{"https://10.0.0.5", true},
		{"https://172.16.10.2", true},
		{"https://192.168.1.50", true},
		{"https://100.64.0.1", true},
		{"https://[fd00::1]", true},
		{"https://[fe80::1]", true},
		{"https://[::ffff:10.0.0.1]", true},
		{"https://[64:ff9b::10.0.0.1]", true},
		{"http://127.0.0.1:5678", false},
		{"https://localhost:5678", true},
		{"https://n8n.internal", true},
		{"http://93.184.216.34", true},
		{"https://user:pass@93.184.216.34", false},
		{"https://93.184.216.34/a/../b", false},
	} {
		cfg, _ := json.Marshal(n8nConfig{BaseURL: tc.url, AllowLoopbackHTTP: tc.allowLoopback})
		val, hErr, sErr := testkit.ValidateConnection(t.Context(), p, testkit.SampleValidateConnectionRequest(cfg, []string{"apiKey"}, secrets), wp.ExchangeOptions{})
		if hErr != nil || sErr != nil || val.Valid {
			t.Errorf("ValidateConnection accepted disallowed URL %q (loopback=%v): val=%+v", tc.url, tc.allowLoopback, val)
		}
	}

	// 3. DNS rebinding guard via shared egress blocks hostname resolving to IMDS.
	rebindProvider := newN8nProvider()
	rebindProvider.lookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
	}
	_, hErr, _ = testkit.TestConnection(t.Context(), rebindProvider, testkit.SampleTestConnectionRequest(validPubCfg, secrets), wp.ExchangeOptions{})
	var pErr *wp.ProviderError
	if !errors.As(hErr, &pErr) || pErr.Code != wp.CodeSSRFBlocked {
		t.Fatalf("expected SSRF_BLOCKED on DNS rebinding, got %v", hErr)
	}

	// 4. Non-loopback StartRun without webhookKey rejected fail-closed.
	noHookSecrets := map[string]string{"apiKey": testN8nAPIKey}
	reqNoHook := testkit.SampleStartRunRequest(validPubCfg, noHookSecrets, "wf-1", wp.DispatchAsync, json.RawMessage(`{}`))
	reqNoHook.TriggerPath = "hook-1"
	reqNoHook.IdempotencyKey = testIdemKey
	_, hErr, _ = testkit.StartRun(t.Context(), p, reqNoHook, wp.ExchangeOptions{})
	if !errors.Is(hErr, wp.ErrRejected) {
		t.Fatalf("expected non-loopback empty webhookKey to be rejected, got %v", hErr)
	}

	// 5. Disallowed / reserved custom headers rejected fail-closed before any HTTP call.
	loopCfg, _ := json.Marshal(n8nConfig{BaseURL: "http://127.0.0.1:5678", AllowLoopbackHTTP: true})
	for _, badHeader := range []wp.HeaderKV{
		{Name: "Authorization", Value: "Bearer bypass"},
		{Name: "X-N8N-API-KEY", Value: "spoof"},
		{Name: "X-Aboard-Webhook-Key", Value: "spoof"},
		{Name: "X-Forwarded-For", Value: "127.0.0.1"},
		{Name: "X-Random-Unlisted", Value: "nope"},
	} {
		req := testkit.SampleStartRunRequest(loopCfg, noHookSecrets, "wf-1", wp.DispatchAsync, json.RawMessage(`{}`))
		req.TriggerPath = "hook-1"
		req.IdempotencyKey = testIdemKey
		req.Headers = []wp.HeaderKV{badHeader}
		_, hErr, _ := testkit.StartRun(t.Context(), p, req, wp.ExchangeOptions{})
		if !errors.Is(hErr, wp.ErrRejected) {
			t.Fatalf("expected disallowed header %+v rejected, got %v", badHeader, hErr)
		}
	}
}
