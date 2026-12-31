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

const testDifyKey = "fixture-dify-secret-key-9911"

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
		URL:    "http://127.0.0.1:18080",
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

func (s *syntheticServer) Addr() net.Addr { return pipeAddr("127.0.0.1:18080") }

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

func newTestDifyProvider(srv *syntheticServer) *difyProvider {
	p := newDifyProvider()
	if srv != nil {
		p.dialRaw = srv.dialRaw
	}
	return p
}

func TestDifyManifestAndComplianceSuite(t *testing.T) {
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
	if !m.AllowsNetwork() || len(m.Actions) != 0 || len(m.Domains) != 1 || m.EffectiveMaxFrameBytes() != maxFrameBytes {
		t.Fatalf("unexpected manifest structure: %+v", m)
	}
	dom := m.Domains[0]
	if dom.ID != wp.DomainID || dom.Contract != wp.Contract || dom.EffectiveScope() != sdk.ScopeWorkspace {
		t.Fatalf("unexpected workflow.provider domain: %+v", dom)
	}

	server := newSyntheticServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testDifyKey {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"message":"unauthorized"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/info":
			io.WriteString(w, `{"name":"Support Desk","description":"Triage flow","mode":"workflow","author_name":"Ops","tags":["support","triage"]}`)
		case "GET /v1/parameters":
			io.WriteString(w, `{"user_input_form":[{"text-input":{"label":"Query","variable":"query","required":true,"max_length":120,"default":"hello"}}]}`)
		case "POST /v1/workflows/run":
			io.WriteString(w, `{"task_id":"task-comp-1","workflow_run_id":"run-comp-1","data":{"id":"run-comp-1","workflow_id":"wf-ver-1","status":"running","total_steps":1,"total_tokens":10}}`)
		case "GET /v1/workflows/run/run-comp-1":
			io.WriteString(w, `{"id":"run-comp-1","workflow_id":"wf-ver-1","status":"succeeded","outputs":{"answer":"ok"},"total_steps":2,"total_tokens":22,"created_at":1735560000,"finished_at":1735560003}`)
		case "GET /v1/workflows/logs":
			io.WriteString(w, `{"data":[{"id":"log-1","workflow_run":{"id":"run-comp-1","status":"succeeded","version":"wf-ver-1","created_at":1735560000,"finished_at":1735560003,"elapsed_time":3.2}}],"total":1,"has_more":false,"page":1,"limit":20}`)
		case "POST /v1/workflows/tasks/task-comp-1/stop":
			io.WriteString(w, `{"result":"success"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	ambiguousSrv := newSyntheticServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, `{"message":"gateway error with `+testDifyKey+`"}`)
	}))

	validCfg, _ := json.Marshal(difyConfig{BaseURL: server.URL + "/v1", AllowLoopbackHTTP: true})
	invalidCfg, _ := json.Marshal(difyConfig{BaseURL: "https://api.dify.ai/wrong", AllowLoopbackHTTP: false})

	testkit.RunComplianceSuite(t, newTestDifyProvider(server), testkit.ComplianceOptions{
		ValidConfig:               validCfg,
		InvalidConfig:             invalidCfg,
		SecretKeys:                []string{"apiKey"},
		Secrets:                   map[string]string{"apiKey": testDifyKey},
		WorkflowRef:               "default",
		Inputs:                    json.RawMessage(`{"query":"hello"}`),
		Dispatch:                  wp.DispatchSync,
		AmbiguousStartRunProvider: newTestDifyProvider(ambiguousSrv),
		ExchangeOptions:           wp.ExchangeOptions{MaxFrameBytes: maxFrameBytes},
	})
}

func TestDifyFullLifecycleAndInputSchemaTranslation(t *testing.T) {
	var mode atomic.Value
	mode.Store("workflow")
	var requests atomic.Int32

	server := newSyntheticServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+testDifyKey || strings.Contains(r.RequestURI, testDifyKey) {
			t.Errorf("invalid Dify auth header")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/info":
			fmt.Fprintf(w, `{"name":"Desk Flow","description":"Handles tickets","mode":%q,"author_name":"Ops","tags":["ops","ops","triage"]}`, mode.Load().(string))
		case "GET /v1/parameters":
			io.WriteString(w, `{
				"user_input_form":[
					{"text-input":{"label":"标题","variable":"title","required":true,"max_length":120,"default":"工单"}},
					{"paragraph":{"label":"详细说明","variable":"detail","required":false,"max_length":2000}},
					{"number":{"label":"优先级","variable":"priority","required":true,"default":"2"}},
					{"select":{"label":"通道","variable":"channel","required":true,"options":["邮件","工单","工单"],"default":"邮件"}},
					{"checkbox":{"label":"加急","variable":"urgent","required":false,"default":true}}
				],
				"api_key":"hidden-value"
			}`)
		case "POST /v1/workflows/ver-1/run":
			var body object
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode run body: %v", err)
			}
			if body["user"] != "caller-1" || body["response_mode"] != "blocking" || obj(body["inputs"])["title"] != "工单" {
				t.Errorf("unexpected run payload: %+v", body)
			}
			io.WriteString(w, `{
				"task_id":"task-1",
				"workflow_run_id":"run-1",
				"data":{
					"id":"run-1",
					"workflow_id":"ver-1",
					"status":"succeeded",
					"outputs":{"answer":"ready","password":"hidden-value","echo":"`+testDifyKey+`","nested":[{"token":"hidden-value"}]},
					"total_steps":3,
					"total_tokens":25,
					"elapsed_time":1.75,
					"created_at":1735560000,
					"finished_at":1735560002
				}
			}`)
		case "GET /v1/workflows/run/run-1":
			io.WriteString(w, `{"id":"run-1","workflow_id":"ver-1","status":"paused","outputs":{},"reasons":[{"form_token":"hidden-value"}]}`)
		case "GET /v1/workflows/logs":
			q := r.URL.Query()
			if q.Get("page") == "1" {
				if q.Get("limit") != "1" || q.Get("keyword") != "A&B" || q.Get("status") != "stopped" || q.Get("created_by_end_user_session_id") != "caller-1" {
					t.Errorf("unexpected log query: %s", q.Encode())
				}
				io.WriteString(w, `{"data":[{"id":"log-1","created_by_end_user":{"session_id":"hidden-value"},"workflow_run":{"id":"run-1","created_at":1735560000,"finished_at":1735560005,"status":"stopped","version":"2026-01-01","elapsed_time":5.0}}],"total":2,"has_more":true,"page":1,"limit":1}`)
			} else if q.Get("page") == "2" {
				io.WriteString(w, `{"data":[{"id":"log-2","workflow_run":{"id":"run-2","created_at":1735560010,"finished_at":1735560012,"status":"succeeded","version":"2026-01-01"}}],"total":2,"has_more":false,"page":2,"limit":1}`)
			} else {
				t.Errorf("unexpected page %q", q.Get("page"))
			}
		case "POST /v1/workflows/tasks/task-1/stop":
			io.WriteString(w, `{"result":"success"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	p := newTestDifyProvider(server)
	cfg, _ := json.Marshal(difyConfig{BaseURL: server.URL + "/v1", AllowLoopbackHTTP: true})
	secrets := map[string]string{"apiKey": testDifyKey}
	opts := wp.ExchangeOptions{MaxFrameBytes: maxFrameBytes, SecretValues: secrets}

	// 1. TestConnection rejects non-workflow app.
	mode.Store("chat")
	tcBad, hErr, sErr := testkit.TestConnection(t.Context(), p, testkit.SampleTestConnectionRequest(cfg, secrets), opts)
	if hErr != nil || sErr != nil || tcBad.OK {
		t.Fatalf("expected non-workflow app to fail test_connection cleanly: resp=%+v h=%v s=%v", tcBad, hErr, sErr)
	}

	// 2. TestConnection succeeds for workflow app.
	mode.Store("workflow")
	tcOK, hErr, sErr := testkit.TestConnection(t.Context(), p, testkit.SampleTestConnectionRequest(cfg, secrets), opts)
	if hErr != nil || sErr != nil || !tcOK.OK || tcOK.AccountLabel != "Desk Flow" {
		t.Fatalf("expected workflow app test_connection OK: resp=%+v h=%v s=%v", tcOK, hErr, sErr)
	}

	// 3. GetWorkflow returns deduplicated tags & metadata.
	wf, hErr, sErr := testkit.GetWorkflow(t.Context(), p, testkit.SampleGetWorkflowRequest(cfg, secrets, "default", ""), opts)
	if hErr != nil || sErr != nil || wf.Name != "Desk Flow" || len(wf.Tags) != 2 || wf.Metadata["authorName"] != "Ops" {
		t.Fatalf("unexpected GetWorkflow: wf=%+v h=%v s=%v", wf, hErr, sErr)
	}

	// 4. GetInputSchema translates Dify user_input_form to standard JSON Schema + UIWidget.
	schemaRes, hErr, sErr := testkit.GetInputSchema(t.Context(), p, testkit.SampleGetInputSchemaRequest(cfg, secrets, "default"), opts)
	if hErr != nil || sErr != nil {
		t.Fatalf("GetInputSchema failed: h=%v s=%v", hErr, sErr)
	}
	if schemaRes.Mode != wp.InputSchemaJSONSchema || schemaRes.Schema == nil {
		t.Fatalf("expected json_schema mode, got %+v", schemaRes)
	}
	props := schemaRes.Schema.Properties
	if props["title"].Type != "string" || props["title"].UIWidget != wp.WidgetInput || props["title"].MaxLength != 120 || props["title"].Default != "工单" {
		t.Fatalf("bad text-input translation: %+v", props["title"])
	}
	if props["detail"].Type != "string" || props["detail"].UIWidget != wp.WidgetTextarea || props["detail"].MaxLength != 2000 {
		t.Fatalf("bad paragraph translation: %+v", props["detail"])
	}
	if props["priority"].Type != "number" || props["priority"].UIWidget != wp.WidgetNumber || fmt.Sprint(props["priority"].Default) != "2" {
		t.Fatalf("bad number translation: %+v", props["priority"])
	}
	if props["channel"].Type != "string" || props["channel"].UIWidget != wp.WidgetSelect || len(props["channel"].Enum) != 2 || props["channel"].Default != "邮件" {
		t.Fatalf("bad select translation: %+v", props["channel"])
	}
	if props["urgent"].Type != "boolean" || props["urgent"].UIWidget != wp.WidgetSwitch || props["urgent"].Default != true {
		t.Fatalf("bad checkbox translation: %+v", props["urgent"])
	}
	if err := schemaRes.Schema.ValidateObject(json.RawMessage(`{"title":"工单","priority":2,"channel":"邮件"}`), 4096); err != nil {
		t.Fatalf("translated schema rejected valid input: %v", err)
	}
	if err := schemaRes.Schema.ValidateObject(json.RawMessage(`{"title":"工单","priority":2,"channel":"非法"}`), 4096); err == nil {
		t.Fatalf("translated schema accepted invalid enum value")
	}

	// 5. StartRun sync with versionPin & secret scrubbing.
	startReq := testkit.SampleStartRunRequest(cfg, secrets, "default", wp.DispatchSync, json.RawMessage(`{"title":"工单"}`))
	startReq.VersionPin = "ver-1"
	startReq.User = "caller-1"
	receipt, hErr, sErr := testkit.StartRun(t.Context(), p, startReq, opts)
	if hErr != nil || sErr != nil {
		t.Fatalf("StartRun failed: h=%v s=%v", hErr, sErr)
	}
	if receipt.Status != wp.StatusSucceeded || receipt.ExternalRunID != "run-1" || receipt.CancelToken != "task-1" || receipt.Version != "ver-1" {
		t.Fatalf("unexpected StartRun receipt: %+v", receipt)
	}
	if receipt.Metrics == nil || receipt.Metrics.TotalSteps != 3 || receipt.Metrics.TotalTokens != 25 || receipt.Metrics.DurationMS != 1750 {
		t.Fatalf("unexpected metrics: %+v", receipt.Metrics)
	}
	if strings.Contains(string(receipt.Outputs), testDifyKey) || strings.Contains(string(receipt.Outputs), "hidden-value") {
		t.Fatalf("secret leaked in outputs: %s", string(receipt.Outputs))
	}
	if receipt.StartedAt != "2024-12-30T12:00:00Z" || receipt.FinishedAt != "2024-12-30T12:00:02Z" {
		t.Fatalf("unexpected RFC3339 timestamps: start=%q finish=%q", receipt.StartedAt, receipt.FinishedAt)
	}

	// 6. GetRun maps paused -> waiting_input with PendingInput and strips form_token.
	got, hErr, sErr := testkit.GetRun(t.Context(), p, testkit.SampleGetRunRequest(cfg, secrets, "run-1", "default"), opts)
	if hErr != nil || sErr != nil {
		t.Fatalf("GetRun failed: h=%v s=%v", hErr, sErr)
	}
	if got.Status != wp.StatusWaitingInput || got.PendingInput == nil || got.PendingInput.InterruptID != "run-1" {
		t.Fatalf("expected waiting_input with PendingInput, got %+v", got)
	}
	rawGot, _ := json.Marshal(got)
	if strings.Contains(string(rawGot), "hidden-value") {
		t.Fatalf("form_token leaked in GetRun: %s", string(rawGot))
	}

	// 7. ListRuns opaque cursor wrapping page + RFC3339 timestamps + canonical status mapping.
	listReq := testkit.SampleListRunsRequest(cfg, secrets)
	listReq.Limit = 1
	listReq.Status = wp.StatusCanceled
	listReq.Filters = map[string]string{"keyword": "A&B", "user": "caller-1"}
	page1, hErr, sErr := testkit.ListRuns(t.Context(), p, listReq, opts)
	if hErr != nil || sErr != nil {
		t.Fatalf("ListRuns page1 failed: h=%v s=%v", hErr, sErr)
	}
	if len(page1.Runs) != 1 || page1.Runs[0].ExternalRunID != "run-1" || page1.Runs[0].Status != wp.StatusCanceled ||
		page1.Runs[0].StartedAt != "2024-12-30T12:00:00Z" || page1.Runs[0].DurationMS != 5000 || page1.NextCursor == "" {
		t.Fatalf("unexpected ListRuns page1: %+v", page1)
	}
	listReq.Cursor = page1.NextCursor
	listReq.Status = ""
	listReq.Filters = nil
	page2, hErr, sErr := testkit.ListRuns(t.Context(), p, listReq, opts)
	if hErr != nil || sErr != nil || len(page2.Runs) != 1 || page2.Runs[0].ExternalRunID != "run-2" || page2.NextCursor != "" {
		t.Fatalf("unexpected ListRuns page2: %+v h=%v s=%v", page2, hErr, sErr)
	}

	// 8. CancelRun confirms task stop.
	cancelRes, hErr, sErr := testkit.CancelRun(t.Context(), p, testkit.SampleCancelRunRequest(cfg, secrets, "run-1", "task-1"), opts)
	if hErr != nil || sErr != nil || !cancelRes.Canceled || cancelRes.Status != wp.StatusCanceled || cancelRes.CancelToken != "task-1" {
		t.Fatalf("unexpected CancelRun: %+v h=%v s=%v", cancelRes, hErr, sErr)
	}
	if requests.Load() != 9 {
		t.Fatalf("unexpected HTTP request count: %d", requests.Load())
	}
}

func TestDifyStreamingProgressFramesAndInterruptedStream(t *testing.T) {
	for _, tc := range []struct {
		name       string
		endFrame   string
		wantStatus wp.RunStatus
	}{
		{"complete", `{"event":"workflow_finished","workflow_run_id":"r1","task_id":"t1","data":{"id":"r1","workflow_id":"ver","status":"succeeded","outputs":{"result":"done"},"total_steps":2,"total_tokens":15}}`, wp.StatusSucceeded},
		{"pause", `{"event":"workflow_paused","workflow_run_id":"r1","task_id":"t1","data":{"id":"r1","workflow_id":"ver","reasons":[{"form_token":"hidden-value"}]}}`, wp.StatusWaitingInput},
		{"dropped", "", wp.StatusUnknown},
		{"mismatched_id", `{"event":"workflow_finished","workflow_run_id":"different","data":{"id":"different","status":"succeeded","outputs":{}}}`, wp.StatusUnknown},
		{"malformed_dup_key", `{"event":"workflow_finished","event":"error"}`, wp.StatusUnknown},
		{"stream_error", `{"event":"error","workflow_run_id":"r1","task_id":"t1","message":"Bearer hidden-secret-tok-9999 and ` + testDifyKey + `"}`, wp.StatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := newSyntheticServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != "/v1/workflows/run" || r.Header.Get("Accept") != "text/event-stream" {
					t.Errorf("incorrect SSE request")
				}
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				fmt.Fprintln(w, "event: ping")
				fmt.Fprintln(w)
				fmt.Fprintln(w, `data: {"event":"workflow_started","workflow_run_id":"r1","task_id":"t1","data":{"id":"r1","workflow_id":"ver"}}`)
				fmt.Fprintln(w)
				for range 135 {
					fmt.Fprintln(w, `data: {"event":"node_finished","workflow_run_id":"r1","task_id":"t1","data":{"id":"node-exec","node_id":"step-1","title":"Review","status":"succeeded","outputs":{"secret":"hidden-value"}}}`)
					fmt.Fprintln(w)
				}
				if tc.endFrame != "" {
					fmt.Fprintf(w, "data: %s\n\n", tc.endFrame)
				}
			}))

			cfg, _ := json.Marshal(difyConfig{BaseURL: server.URL + "/v1", AllowLoopbackHTTP: true})
			secrets := map[string]string{"apiKey": testDifyKey}
			var mu sync.Mutex
			var progressCount int
			opts := wp.ExchangeOptions{
				MaxFrameBytes: maxFrameBytes,
				SecretValues:  secrets,
				OnProgress: func(ev wp.ProgressEvent) {
					mu.Lock()
					progressCount++
					mu.Unlock()
					if strings.Contains(ev.Message, testDifyKey) || strings.Contains(ev.Title, "hidden-value") {
						t.Errorf("secret leaked in progress event: %+v", ev)
					}
				},
			}
			req := testkit.SampleStartRunRequest(cfg, secrets, "default", wp.DispatchStream, json.RawMessage(`{}`))
			receipt, hErr, sErr := testkit.StartRun(t.Context(), newTestDifyProvider(server), req, opts)
			if hErr != nil || sErr != nil {
				t.Fatalf("streaming StartRun wire error: h=%v s=%v", hErr, sErr)
			}
			if receipt.Status != tc.wantStatus || receipt.ExternalRunID != "r1" || receipt.CancelToken != "t1" ||
				!receipt.EventsTruncated || len(receipt.StepEvents) != maxStepEventsCap || calls.Load() != 1 {
				t.Fatalf("unexpected stream receipt: status=%s want=%s run=%q task=%q trunc=%v events=%d calls=%d",
					receipt.Status, tc.wantStatus, receipt.ExternalRunID, receipt.CancelToken, receipt.EventsTruncated, len(receipt.StepEvents), calls.Load())
			}
			mu.Lock()
			gotProgress := progressCount
			mu.Unlock()
			if gotProgress < 10 {
				t.Fatalf("expected real-time streaming progress frames, got %d", gotProgress)
			}
			if tc.wantStatus == wp.StatusUnknown && receipt.Retryable {
				t.Fatalf("C-07 violation: unknown receipt marked retryable")
			}
			if tc.name == "complete" && !strings.Contains(string(receipt.Outputs), `"result":"done"`) {
				t.Fatalf("missing final outputs: %s", string(receipt.Outputs))
			}
			if strings.Contains(receipt.ErrorSummary, testDifyKey) || strings.Contains(receipt.ErrorSummary, "hidden-secret-tok-9999") {
				t.Fatalf("secret leaked in errorSummary: %q", receipt.ErrorSummary)
			}
		})
	}
}

func TestDifyC07UnknownAndUnconfirmedStop(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		body string
		want wp.RunStatus
	}{
		{"redirect_301", 301, "", wp.StatusUnknown},
		{"timeout_408", 408, "", wp.StatusUnknown},
		{"ratelimit_429", 429, "", wp.StatusUnknown},
		{"bad_gateway_502", 502, `{"message":"err ` + testDifyKey + `"}`, wp.StatusUnknown},
		{"unauthorized_401", 401, `{"message":"bad key ` + testDifyKey + `"}`, wp.StatusFailed},
		{"id_conflict", 200, `{"workflow_run_id":"r1","data":{"id":"other","status":"succeeded","outputs":{}}}`, wp.StatusUnknown},
		{"dup_status_key", 200, `{"workflow_run_id":"r1","data":{"id":"r1","status":"succeeded","status":"failed"}}`, wp.StatusUnknown},
		{"succeeded_no_outputs", 200, `{"workflow_run_id":"r1","data":{"id":"r1","status":"succeeded"}}`, wp.StatusUnknown},
		{"partial_succeeded", 200, `{"workflow_run_id":"r1","data":{"id":"r1","status":"partial-succeeded","error":"Bearer secret_token_999999"}}`, wp.StatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := newSyntheticServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "/v1/forbidden")
				w.WriteHeader(tc.code)
				io.WriteString(w, tc.body)
			}))

			cfg, _ := json.Marshal(difyConfig{BaseURL: srv.URL + "/v1", AllowLoopbackHTTP: true})
			secrets := map[string]string{"apiKey": testDifyKey}
			opts := wp.ExchangeOptions{MaxFrameBytes: maxFrameBytes, SecretValues: secrets}
			receipt, hErr, sErr := testkit.StartRun(t.Context(), newTestDifyProvider(srv), testkit.SampleStartRunRequest(cfg, secrets, "default", wp.DispatchSync, json.RawMessage(`{}`)), opts)
			if hErr != nil || sErr != nil {
				t.Fatalf("unexpected wire error: h=%v s=%v", hErr, sErr)
			}
			if receipt.Status != tc.want || receipt.Retryable || calls.Load() != 1 {
				t.Fatalf("%s: got status=%s retryable=%v calls=%d, want status=%s", tc.name, receipt.Status, receipt.Retryable, calls.Load(), tc.want)
			}
			if strings.Contains(receipt.ErrorSummary, testDifyKey) || strings.Contains(receipt.ErrorSummary, "secret_token_999999") {
				t.Fatalf("secret leaked in errorSummary: %q", receipt.ErrorSummary)
			}
		})
	}

	// Unconfirmed stop, version mismatch, GetRun ID mismatch, and uncommitted trailing SSE frame -> all unknown.
	var requests atomic.Int32
	srv := newSyntheticServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/v1/workflows/tasks/task-1/stop":
			io.WriteString(w, `{"result":"waiting"}`)
		case "/v1/workflows/run/run-1":
			io.WriteString(w, `{"id":"other","status":"succeeded","outputs":{"answer":"hidden-value"}}`)
		case "/v1/workflows/original/run":
			io.WriteString(w, `{"workflow_run_id":"r1","task_id":"t1","data":{"id":"r1","workflow_id":"other","status":"succeeded","outputs":{}}}`)
		case "/v1/workflows/run":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"event\":\"workflow_started\",\"task_id\":\"t1\",\"workflow_run_id\":\"r1\",\"data\":{\"id\":\"r1\"}}\n\n")
			io.WriteString(w, `data: {"event":"workflow_finished","task_id":"t1","workflow_run_id":"r1","data":{"id":"r1","status":"succeeded","outputs":{}}}`)
		}
	}))

	cfg, _ := json.Marshal(difyConfig{BaseURL: srv.URL + "/v1", AllowLoopbackHTTP: true})
	secrets := map[string]string{"apiKey": testDifyKey}
	opts := wp.ExchangeOptions{MaxFrameBytes: maxFrameBytes, SecretValues: secrets}
	p := newTestDifyProvider(srv)

	stopRes, hErr, sErr := testkit.CancelRun(t.Context(), p, testkit.SampleCancelRunRequest(cfg, secrets, "run-1", "task-1"), opts)
	if hErr != nil || sErr != nil || stopRes.Status != wp.StatusUnknown || stopRes.Canceled || stopRes.Retryable {
		t.Fatalf("unconfirmed stop must be unknown: %+v h=%v s=%v", stopRes, hErr, sErr)
	}
	getRes, hErr, sErr := testkit.GetRun(t.Context(), p, testkit.SampleGetRunRequest(cfg, secrets, "run-1", "default"), opts)
	if hErr != nil || sErr != nil || getRes.Status != wp.StatusUnknown {
		t.Fatalf("mismatched GetRun must be unknown: %+v h=%v s=%v", getRes, hErr, sErr)
	}
	verReq := testkit.SampleStartRunRequest(cfg, secrets, "default", wp.DispatchSync, json.RawMessage(`{}`))
	verReq.VersionPin = "original"
	verRes, hErr, sErr := testkit.StartRun(t.Context(), p, verReq, opts)
	if hErr != nil || sErr != nil || verRes.Status != wp.StatusUnknown {
		t.Fatalf("mismatched versionPin must be unknown: %+v h=%v s=%v", verRes, hErr, sErr)
	}
	streamRes, hErr, sErr := testkit.StartRun(t.Context(), p, testkit.SampleStartRunRequest(cfg, secrets, "default", wp.DispatchStream, json.RawMessage(`{}`)), opts)
	if hErr != nil || sErr != nil || streamRes.Status != wp.StatusUnknown {
		t.Fatalf("uncommitted trailing SSE frame must be unknown: %+v h=%v s=%v", streamRes, hErr, sErr)
	}
	if requests.Load() != 4 {
		t.Fatalf("unexpected redispatch count: %d", requests.Load())
	}
}

func TestDifySharedEgressSSRFAndDNSRebinding(t *testing.T) {
	p := newDifyProvider()
	secrets := map[string]string{"apiKey": testDifyKey}

	blockedURLs := []string{
		"http://127.0.0.1/v1",
		"https://localhost/v1",
		"https://service.internal/v1",
		"https://10.0.0.2/v1",
		"https://169.254.169.254/v1",
		"https://[::ffff:127.0.0.1]/v1",
		"https://[fd00::1]/v1",
		"https://[64:ff9b::10.0.0.1]/v1",
		"https://100.64.0.1/v1",
		"http://example.org/v1",
		"https://user:pass@example.org/v1",
		"https://example.org/v1?x=1",
		"https://example.org/v1/../v1",
		"https://example.org",
	}
	for _, uri := range blockedURLs {
		cfg, _ := json.Marshal(difyConfig{BaseURL: uri, AllowLoopbackHTTP: false})
		val, hErr, sErr := testkit.ValidateConnection(t.Context(), p, testkit.SampleValidateConnectionRequest(cfg, []string{"apiKey"}, secrets), wp.ExchangeOptions{})
		if hErr != nil || sErr != nil || val.Valid {
			t.Errorf("ValidateConnection accepted disallowed URL %q: val=%+v h=%v s=%v", uri, val, hErr, sErr)
		}
	}

	// DNS rebinding to private/loopback IP must fail closed at egress DialContext with SSRF_BLOCKED.
	rebindProvider := newDifyProvider()
	rebindProvider.lookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("169.254.169.254")}, nil
	}
	cfg, _ := json.Marshal(difyConfig{BaseURL: "https://rebind.example.org/v1", AllowLoopbackHTTP: true})
	_, hErr, _ := testkit.TestConnection(t.Context(), rebindProvider, testkit.SampleTestConnectionRequest(cfg, secrets), wp.ExchangeOptions{})
	var pErr *wp.ProviderError
	if !errors.As(hErr, &pErr) || pErr.Code != wp.CodeSSRFBlocked {
		t.Fatalf("expected SSRF_BLOCKED on DNS rebinding, got %v", hErr)
	}
}
