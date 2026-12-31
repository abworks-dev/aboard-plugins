package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/testkit"
)

const (
	testCozeToken   = "pat_synthetic_coze_token_9876543210"
	testCozeBaseURL = "http://127.0.0.1:18888"
)

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeHTTPServer(t *testing.T, handler http.Handler) func(context.Context, string, string) (net.Conn, error) {
	t.Helper()
	ln := &pipeListener{
		conns:  make(chan net.Conn, 64),
		closed: make(chan struct{}),
	}
	srv := &http.Server{Handler: handler}
	go func() {
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		ln.once.Do(func() { close(ln.closed) })
		_ = srv.Close()
	})
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		clientConn, serverConn := net.Pipe()
		select {
		case ln.conns <- serverConn:
			return clientConn, nil
		case <-ln.closed:
			_ = clientConn.Close()
			_ = serverConn.Close()
			return nil, net.ErrClosed
		case <-ctx.Done():
			_ = clientConn.Close()
			_ = serverConn.Close()
			return nil, ctx.Err()
		}
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr("127.0.0.1:18888") }

func newSyntheticCozeProvider(t *testing.T) (*cozeProvider, *atomic.Int32) {
	t.Helper()
	var resumeCount atomic.Int32
	mux := http.NewServeMux()

	requireAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer "+testCozeToken {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":4100,"msg":"unauthorized token"}`))
			return false
		}
		return true
	}

	mux.HandleFunc("/v1/workflows", func(w http.ResponseWriter, r *http.Request) {
		if !requireAuth(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("workspace_id") == "forbidden-space" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":4101,"msg":"scope missing list permission"}`))
			return
		}
		page := r.URL.Query().Get("page_num")
		if page == "2" {
			_, _ = w.Write([]byte(`{
				"code": 0,
				"msg": "",
				"data": {
					"items": [
						{"workflow_id": "wf-7002", "workflow_name": "周报润色流", "description": "润色周报内容", "updated_at": 1767096000, "published": true}
					],
					"has_more": false
				}
			}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"code": 0,
			"msg": "",
			"data": {
				"items": [
					{"workflow_id": "wf-7001", "workflow_name": "竞品研报生成", "description": "自动汇总竞品动态并支持人工确认", "updated_at": 1767092400, "published": true}
				],
				"has_more": true
			}
		}`))
	})

	mux.HandleFunc("/v1/workspaces", func(w http.ResponseWriter, r *http.Request) {
		if !requireAuth(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"","data":{"workspaces":[{"id":"space-1","name":"Default"}]}}`))
	})

	mux.HandleFunc("/v1/workflows/wf-7001", func(w http.ResponseWriter, r *http.Request) {
		if !requireAuth(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"code": 0,
			"msg": "",
			"data": {
				"workflow_detail": {
					"workflow_id": "wf-7001",
					"workflow_name": "竞品研报生成",
					"description": "自动汇总竞品动态并支持人工确认",
					"version": "v2026.12",
					"updated_at": 1767092400,
					"published": true,
					"app_id": "app-9001"
				},
				"input": {
					"parameters": {
						"prompt": {"type": "string", "description": "分析主题", "required": true},
						"depth": {"type": "integer", "description": "检索深度", "default_value": 3},
						"include_charts": {"type": "boolean", "description": "是否附带图表", "default_value": true},
						"tone": {"type": "string", "description": "报告风格", "enum": ["concise", "detailed"]},
						"extra_meta": {"type": "object", "description": "附加 JSON 上下文"}
					}
				}
			}
		}`))
	})

	mux.HandleFunc("/v1/workflows/wf-fallback-1", func(w http.ResponseWriter, r *http.Request) {
		if !requireAuth(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":4101,"msg":"pat lacks workflow inspect scope"}`))
	})

	mux.HandleFunc("/v1/workflow/run", func(w http.ResponseWriter, r *http.Request) {
		if !requireAuth(w, r) {
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")

		switch wfID, _ := req["workflow_id"].(string); wfID {
		case "wf-secret-echo":
			_, _ = w.Write([]byte(fmt.Sprintf(`{
				"code": 0,
				"msg": "",
				"execute_id": "exec-echo-1",
				"data": "{\"summary\":\"leaked %s and Bearer secret_value_999999\"}",
				"usage": {"token_count": 12}
			}`, testCozeToken)))
			return
		case "wf-500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":5000,"msg":"internal error"}`))
			return
		case "wf-no-exec-id":
			_, _ = w.Write([]byte(`{"code":0,"msg":"","data":"{\"ok\":true}"}`))
			return
		}

		isAsync, _ := req["is_async"].(bool)
		if isAsync {
			_, _ = w.Write([]byte(`{
				"code": 0,
				"msg": "",
				"execute_id": "exec-async-42",
				"debug_url": "https://www.coze.cn/work_flow?execute_id=exec-async-42"
			}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"code": 0,
			"msg": "",
			"execute_id": "exec-sync-100",
			"data": "{\"report\":\"Q4 竞品分析完成\",\"score\":95}",
			"debug_url": "https://www.coze.cn/work_flow?execute_id=exec-sync-100",
			"usage": {"input_count": 120, "output_count": 340, "token_count": 460}
		}`))
	})

	mux.HandleFunc("/v1/workflow/stream_run", func(w http.ResponseWriter, r *http.Request) {
		if !requireAuth(w, r) {
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		wfID, _ := req["workflow_id"].(string)

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if wfID == "wf-truncated" {
			_, _ = fmt.Fprint(w, "event: Message\ndata: {\"execute_id\":\"exec-trunc-1\",\"node_id\":\"n1\",\"node_title\":\"初稿\",\"content\":\"partial\"}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			return
		}

		if wfID == "wf-interrupt" {
			_, _ = fmt.Fprint(w, "event: Message\ndata: {\"execute_id\":\"exec-hitl-7\",\"node_id\":\"n1\",\"node_title\":\"数据收集\",\"content\":\"已收集 5 份报告\",\"node_is_finish\":true,\"usage\":{\"token_count\":80}}\n\n")
			_, _ = fmt.Fprint(w, "event: Interrupt\ndata: {\"execute_id\":\"exec-hitl-7\",\"node_id\":\"n2\",\"node_title\":\"人工审批\",\"interrupt_data\":{\"event_id\":\"evt-int-99\",\"type\":2,\"data\":\"{\\\"content\\\":\\\"是否允许对外发布这份研报？\\\",\\\"options\\\":[{\\\"name\\\":\\\"批准发布\\\"},{\\\"name\\\":\\\"退回修改\\\"}]}\"}}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			return
		}

		_, _ = fmt.Fprint(w, "event: Message\ndata: {\"execute_id\":\"exec-stream-1\",\"node_id\":\"n1\",\"node_title\":\"摘要节点\",\"content\":\"第一段摘要\",\"node_is_finish\":false,\"usage\":{\"token_count\":50}}\n\n")
		_, _ = fmt.Fprint(w, "event: Message\ndata: {\"execute_id\":\"exec-stream-1\",\"node_id\":\"n1\",\"node_title\":\"摘要节点\",\"content\":\"第二段结论\",\"node_is_finish\":true,\"usage\":{\"token_count\":70}}\n\n")
		_, _ = fmt.Fprint(w, "event: Done\ndata: {\"execute_id\":\"exec-stream-1\",\"debug_url\":\"https://www.coze.cn/work_flow?execute_id=exec-stream-1\"}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	})

	mux.HandleFunc("/v1/workflow/stream_resume", func(w http.ResponseWriter, r *http.Request) {
		if !requireAuth(w, r) {
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["event_id"] != "evt-int-99" || req["resume_data"] != "批准发布" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":4000,"msg":"unexpected resume payload"}`))
			return
		}
		resumeCount.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: Message\ndata: {\"execute_id\":\"exec-hitl-7\",\"node_id\":\"n3\",\"node_title\":\"发布节点\",\"content\":\"已发布至目标渠道\",\"node_is_finish\":true,\"usage\":{\"token_count\":45}}\n\n")
		_, _ = fmt.Fprint(w, "event: Done\ndata: {\"execute_id\":\"exec-hitl-7\",\"debug_url\":\"https://www.coze.cn/work_flow?execute_id=exec-hitl-7\"}\n\n")
	})

	mux.HandleFunc("/v1/workflows/wf-7001/run_histories/exec-sync-100", func(w http.ResponseWriter, r *http.Request) {
		if !requireAuth(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"code": 0,
			"msg": "",
			"data": [{
				"execute_id": "exec-sync-100",
				"execute_status": "Success",
				"output": "{\"Output\":\"{\\\"report\\\":\\\"Q4 竞品分析完成\\\"}\"}",
				"create_time": 1767092400,
				"update_time": 1767092460,
				"debug_url": "https://www.coze.cn/work_flow?execute_id=exec-sync-100",
				"usage": {"token_count": 460}
			}]
		}`))
	})

	mux.HandleFunc("/v1/workflows/wf-7001/run_histories", func(w http.ResponseWriter, r *http.Request) {
		if !requireAuth(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"code": 0,
			"msg": "",
			"data": [
				{
					"execute_id": "exec-sync-100",
					"execute_status": "Success",
					"create_time": 1767092400,
					"update_time": 1767092460,
					"debug_url": "https://www.coze.cn/work_flow?execute_id=exec-sync-100"
				},
				{
					"execute_id": "exec-fail-200",
					"execute_status": "Fail",
					"error_message": "model quota exceeded",
					"create_time": 1767092500,
					"update_time": 1767092520
				}
			]
		}`))
	})

	p := newProvider()
	p.dialRaw = newPipeHTTPServer(t, mux)
	return p, &resumeCount
}

func TestCozeComplianceSuite(t *testing.T) {
	provider, _ := newSyntheticCozeProvider(t)
	brokenProvider := &cozeProvider{
		now:     func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
		timeout: 5 * time.Second,
		dialRaw: newPipeHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`upstream gateway timeout`))
		})),
	}

	validCfg, _ := json.Marshal(cozeConfig{
		BaseURL:           testCozeBaseURL,
		SpaceID:           "space-1",
		AllowLoopbackHTTP: true,
	})
	invalidCfg := json.RawMessage(`{"baseUrl":"ftp://invalid.example.com","configuredWorkflowsJson":"not-json"}`)

	testkit.RunComplianceSuite(t, provider, testkit.ComplianceOptions{
		ValidConfig:               validCfg,
		InvalidConfig:             invalidCfg,
		SecretKeys:                []string{"apiToken"},
		Secrets:                   map[string]string{"apiToken": testCozeToken},
		WorkflowRef:               "wf-7001",
		Inputs:                    json.RawMessage(`{"prompt":"分析 Aboard 插件生态"}`),
		Dispatch:                  wp.DispatchSync,
		AmbiguousStartRunProvider: brokenProvider,
	})
}

func TestCozeCatalogSchemaAndFallback(t *testing.T) {
	provider, _ := newSyntheticCozeProvider(t)
	ctx := context.Background()
	secrets := map[string]string{"apiToken": testCozeToken}

	cfg, _ := json.Marshal(cozeConfig{
		BaseURL:           testCozeBaseURL + "/v1",
		SpaceID:           "space-1",
		AllowLoopbackHTTP: true,
	})

	// 1. Cursor pagination on ListWorkflows.
	p1, hErr, sErr := testkit.ListWorkflows(ctx, provider, testkit.SampleListWorkflowsRequest(cfg, secrets), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil {
		t.Fatalf("list_workflows page 1 failed: host=%v serve=%v", hErr, sErr)
	}
	if len(p1.Workflows) != 1 || p1.Workflows[0].WorkflowRef != "wf-7001" || p1.NextCursor == "" {
		t.Fatalf("unexpected page 1: %+v", p1)
	}
	req2 := testkit.SampleListWorkflowsRequest(cfg, secrets)
	req2.Cursor = p1.NextCursor
	p2, hErr, sErr := testkit.ListWorkflows(ctx, provider, req2, wp.ExchangeOptions{})
	if hErr != nil || sErr != nil {
		t.Fatalf("list_workflows page 2 failed: host=%v serve=%v", hErr, sErr)
	}
	if len(p2.Workflows) != 1 || p2.Workflows[0].WorkflowRef != "wf-7002" || p2.NextCursor != "" {
		t.Fatalf("unexpected page 2: %+v", p2)
	}

	// 2. GetWorkflow versionMatched check.
	detail, hErr, sErr := testkit.GetWorkflow(ctx, provider, testkit.SampleGetWorkflowRequest(cfg, secrets, "wf-7001", "v2026.12"), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || !detail.VersionMatched || detail.Name != "竞品研报生成" {
		t.Fatalf("unexpected workflow detail: %+v host=%v serve=%v", detail, hErr, sErr)
	}
	detailDrift, hErr, sErr := testkit.GetWorkflow(ctx, provider, testkit.SampleGetWorkflowRequest(cfg, secrets, "wf-7001", "v-old"), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || detailDrift.VersionMatched {
		t.Fatalf("expected versionMatched=false on drift, got %+v", detailDrift)
	}

	// 3. GetInputSchema translation -> standard OptionsSchema + uiWidget.
	schemaRes, hErr, sErr := testkit.GetInputSchema(ctx, provider, testkit.SampleGetInputSchemaRequest(cfg, secrets, "wf-7001"), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil {
		t.Fatalf("get_input_schema failed: host=%v serve=%v", hErr, sErr)
	}
	if schemaRes.Mode != wp.InputSchemaJSONSchema || schemaRes.Schema == nil {
		t.Fatalf("expected json_schema mode, got %+v", schemaRes)
	}
	props := schemaRes.Schema.Properties
	if props["prompt"].UIWidget != wp.WidgetTextarea || props["depth"].Type != "integer" ||
		props["include_charts"].UIWidget != wp.WidgetSwitch || props["tone"].UIWidget != wp.WidgetSelect ||
		props["extra_meta"].UIWidget != wp.WidgetJSON {
		t.Fatalf("unexpected translated schema properties: %+v", props)
	}

	// 4. configuredWorkflowsJson fallback when PAT lacks list scope (HTTP 403).
	fallbackCfg, _ := json.Marshal(cozeConfig{
		BaseURL:           testCozeBaseURL,
		SpaceID:           "forbidden-space",
		AllowLoopbackHTTP: true,
		ConfiguredWorkflowsJSON: `[{
			"workflowId": "wf-fallback-1",
			"name": "受限令牌预设工作流",
			"description": "PAT 无枚举权限时的回退条目",
			"version": "1.0",
			"parameters": [{"name":"topic","type":"string","required":true,"widget":"textarea"}]
		}]`,
	})
	fbList, hErr, sErr := testkit.ListWorkflows(ctx, provider, testkit.SampleListWorkflowsRequest(fallbackCfg, secrets), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || len(fbList.Workflows) != 1 || fbList.Workflows[0].WorkflowRef != "wf-fallback-1" {
		t.Fatalf("expected configuredWorkflowsJson fallback, got %+v host=%v serve=%v", fbList, hErr, sErr)
	}
	fbSchema, hErr, sErr := testkit.GetInputSchema(ctx, provider, testkit.SampleGetInputSchemaRequest(fallbackCfg, secrets, "wf-fallback-1"), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || fbSchema.Schema == nil || fbSchema.Schema.Properties["topic"].UIWidget != wp.WidgetTextarea {
		t.Fatalf("expected fallback input schema, got %+v host=%v serve=%v", fbSchema, hErr, sErr)
	}
}

func TestCozeSyncAsyncStreamInterruptResumeAndC07(t *testing.T) {
	provider, resumeCount := newSyntheticCozeProvider(t)
	ctx := context.Background()
	secrets := map[string]string{"apiToken": testCozeToken}
	cfg, _ := json.Marshal(cozeConfig{
		BaseURL:           testCozeBaseURL,
		SpaceID:           "space-1",
		AllowLoopbackHTTP: true,
	})

	// 1. Sync run.
	syncRec, hErr, sErr := testkit.StartRun(ctx, provider, testkit.SampleStartRunRequest(cfg, secrets, "wf-7001", wp.DispatchSync, json.RawMessage(`{"prompt":"hello"}`)), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || syncRec.Status != wp.StatusSucceeded || syncRec.ExternalRunID != "wf-7001:exec-sync-100" {
		t.Fatalf("sync start_run failed: %+v host=%v serve=%v", syncRec, hErr, sErr)
	}
	if syncRec.Metrics == nil || syncRec.Metrics.TotalTokens != 460 || len(syncRec.Artifacts) != 1 {
		t.Fatalf("unexpected sync metrics/artifacts: %+v", syncRec)
	}

	// 2. Async run -> queued.
	asyncRec, hErr, sErr := testkit.StartRun(ctx, provider, testkit.SampleStartRunRequest(cfg, secrets, "wf-7001", wp.DispatchAsync, json.RawMessage(`{"prompt":"async"}`)), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || asyncRec.Status != wp.StatusQueued || asyncRec.ExternalRunID != "wf-7001:exec-async-42" {
		t.Fatalf("async start_run failed: %+v host=%v serve=%v", asyncRec, hErr, sErr)
	}

	// 3. Stream run with live ProgressEvent frames.
	var streamEvents []wp.ProgressEvent
	streamRec, hErr, sErr := testkit.StartRun(ctx, provider, testkit.SampleStartRunRequest(cfg, secrets, "wf-7001", wp.DispatchStream, json.RawMessage(`{"prompt":"stream"}`)), wp.ExchangeOptions{
		OnProgress: func(ev wp.ProgressEvent) {
			streamEvents = append(streamEvents, ev)
		},
	})
	if hErr != nil || sErr != nil || streamRec.Status != wp.StatusSucceeded {
		t.Fatalf("stream start_run failed: %+v host=%v serve=%v", streamRec, hErr, sErr)
	}
	if len(streamEvents) < 3 {
		t.Fatalf("expected >= 3 streaming progress frames, got %d", len(streamEvents))
	}

	// 4. Stream HITL Interrupt -> waiting_input + PendingInput -> ResumeRun!
	intRec, hErr, sErr := testkit.StartRun(ctx, provider, testkit.SampleStartRunRequest(cfg, secrets, "wf-interrupt", wp.DispatchStream, json.RawMessage(`{"prompt":"approve"}`)), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil {
		t.Fatalf("interrupt stream_run failed: host=%v serve=%v", hErr, sErr)
	}
	if intRec.Status != wp.StatusWaitingInput || intRec.PendingInput == nil {
		t.Fatalf("expected waiting_input with PendingInput, got %+v", intRec)
	}
	if intRec.PendingInput.InterruptID != "evt-int-99" || intRec.PendingInput.InterruptType != "2" || len(intRec.PendingInput.Actions) != 2 {
		t.Fatalf("unexpected PendingInput: %+v", intRec.PendingInput)
	}

	var resumeEvents []wp.ProgressEvent
	resumeReq := testkit.SampleResumeRunRequest(cfg, secrets, intRec.ExternalRunID, intRec.PendingInput.InterruptID, "", json.RawMessage(`{"answer":"批准发布"}`))
	resumeReq.WorkflowRef = "wf-interrupt"
	resumeReq.InterruptType = intRec.PendingInput.InterruptType
	resumed, hErr, sErr := testkit.ResumeRun(ctx, provider, resumeReq, wp.ExchangeOptions{
		OnProgress: func(ev wp.ProgressEvent) {
			resumeEvents = append(resumeEvents, ev)
		},
	})
	if hErr != nil || sErr != nil || resumed.Status != wp.StatusSucceeded || resumeCount.Load() != 1 {
		t.Fatalf("resume_run failed: %+v count=%d host=%v serve=%v", resumed, resumeCount.Load(), hErr, sErr)
	}
	if len(resumeEvents) < 2 {
		t.Fatalf("expected streaming progress frames on resume_run, got %d", len(resumeEvents))
	}

	// 5. GetRun & ListRuns.
	got, hErr, sErr := testkit.GetRun(ctx, provider, testkit.SampleGetRunRequest(cfg, secrets, "wf-7001:exec-sync-100", ""), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || got.Status != wp.StatusSucceeded || got.StartedAt == "" {
		t.Fatalf("get_run failed: %+v host=%v serve=%v", got, hErr, sErr)
	}
	listReq := testkit.SampleListRunsRequest(cfg, secrets)
	listReq.WorkflowRef = "wf-7001"
	listReq.Status = wp.StatusFailed
	runs, hErr, sErr := testkit.ListRuns(ctx, provider, listReq, wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || len(runs.Runs) != 1 || runs.Runs[0].Status != wp.StatusFailed {
		t.Fatalf("list_runs status filter failed: %+v host=%v serve=%v", runs, hErr, sErr)
	}

	// 6. C-07 unknown on HTTP 500, missing execute_id, and truncated stream.
	for _, tc := range []struct {
		name string
		wf   string
		mode wp.DispatchMode
	}{
		{"http_500", "wf-500", wp.DispatchSync},
		{"missing_execute_id", "wf-no-exec-id", wp.DispatchSync},
		{"truncated_stream", "wf-truncated", wp.DispatchStream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, hErr, sErr := testkit.StartRun(ctx, provider, testkit.SampleStartRunRequest(cfg, secrets, tc.wf, tc.mode, json.RawMessage(`{}`)), wp.ExchangeOptions{})
			if hErr != nil || sErr != nil {
				t.Fatalf("expected C-07 unknown receipt, got wire error: host=%v serve=%v", hErr, sErr)
			}
			if rec.Status != wp.StatusUnknown || rec.Retryable || rec.Investigation == nil {
				t.Fatalf("expected status=unknown retryable=false investigation!=nil, got %+v", rec)
			}
		})
	}

	// 7. Secret scrubbing: upstream echoing PAT must be scrubbed cleanly without triggering ErrSecretLeak.
	scrubRec, hErr, sErr := testkit.StartRun(ctx, provider, testkit.SampleStartRunRequest(cfg, secrets, "wf-secret-echo", wp.DispatchSync, json.RawMessage(`{}`)), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil {
		t.Fatalf("upstream secret echo should be scrubbed cleanly, got host=%v serve=%v", hErr, sErr)
	}
	if strings.Contains(string(scrubRec.Outputs), testCozeToken) {
		t.Fatalf("secret leaked into outputs: %s", string(scrubRec.Outputs))
	}
}

func TestCozeValidateOfflineSSRFAndDNSRebindingBlocked(t *testing.T) {
	ctx := context.Background()
	res, hErr, sErr := testkit.ValidateConnection(ctx, newProvider(), testkit.SampleValidateConnectionRequest(
		json.RawMessage(`{"baseUrl":"https://api.coze.cn"}`),
		nil,
		nil,
	), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || res.Valid {
		t.Fatalf("expected validation failure without apiToken: %+v host=%v serve=%v", res, hErr, sErr)
	}

	ssrfRes, hErr, sErr := testkit.ValidateConnection(ctx, newProvider(), testkit.SampleValidateConnectionRequest(
		json.RawMessage(`{"baseUrl":"http://127.0.0.1:8888","allowLoopbackHttp":false}`),
		[]string{"apiToken"},
		nil,
	), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || ssrfRes.Valid || ssrfRes.Issues[0].Code != "ssrf_blocked" {
		t.Fatalf("expected ssrf_blocked issue, got %+v host=%v serve=%v", ssrfRes, hErr, sErr)
	}

	// DNS rebinding to RFC1918 private IP must be blocked before DialRaw is ever invoked.
	dialInvoked := false
	dnsBlockedProvider := newProvider()
	dnsBlockedProvider.lookupNetIP = func(_ context.Context, _, _ string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
	}
	dnsBlockedProvider.dialRaw = func(_ context.Context, _, _ string) (net.Conn, error) {
		dialInvoked = true
		return nil, errors.New("must not be dialed")
	}
	tcRes, hErr, sErr := testkit.TestConnection(ctx, dnsBlockedProvider, testkit.SampleTestConnectionRequest(
		json.RawMessage(`{"baseUrl":"https://api.coze.cn","spaceId":"space-1"}`),
		map[string]string{"apiToken": testCozeToken},
	), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || tcRes.OK || tcRes.ErrorCode != wp.CodeSSRFBlocked || dialInvoked {
		t.Fatalf("expected SSRF_BLOCKED without dialing, got res=%+v dialInvoked=%t host=%v serve=%v", tcRes, dialInvoked, hErr, sErr)
	}

	// Unsupported cancel_run must fail closed at handshake.
	_, hErr, sErr = testkit.CancelRun(ctx, newProvider(), testkit.SampleCancelRunRequest(
		json.RawMessage(`{"baseUrl":"https://api.coze.cn"}`),
		map[string]string{"apiToken": testCozeToken},
		"wf-7001:exec-1",
		"",
	), wp.ExchangeOptions{})
	if !errors.Is(hErr, wp.ErrRejected) || !errors.Is(sErr, wp.ErrUnsupportedAction) {
		t.Fatalf("expected cancel_run to fail closed as unsupported: host=%v serve=%v", hErr, sErr)
	}
}
