package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/testkit"
)

func TestN8nPublishedIdentityAndUnboundWebhookRejected(t *testing.T) {
	var posts atomic.Int32
	s := newSyntheticServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/workflows/w1":
			fmt.Fprint(w, `{"id":"w1","name":"One","active":true,"versionId":"draft","activeVersion":{"versionId":"live","nodes":[{"name":"Hook","type":"n8n-nodes-base.webhook","parameters":{"httpMethod":"POST","path":"bound","authentication":"headerAuth"}}]}}`)
		default:
			posts.Add(1)
			fmt.Fprint(w, `{"executionId":"exec-test","accepted":true}`)
		}
	}))

	p := newTestN8nProvider(s)
	cfg, _ := json.Marshal(n8nConfig{BaseURL: s.URL, AllowLoopbackHTTP: true})
	secrets := map[string]string{"apiKey": testN8nAPIKey, "webhookKey": testN8nHookKey}
	opts := wp.ExchangeOptions{MaxFrameBytes: maxAdapterFrameBytes, SecretValues: secrets}

	wf, hErr, sErr := testkit.GetWorkflow(t.Context(), p, testkit.SampleGetWorkflowRequest(cfg, secrets, "w1", "live"), opts)
	if hErr != nil || sErr != nil || !wf.VersionMatched || wf.Version != "live" {
		t.Fatalf("draft revision displaced published version: wf=%+v h=%v s=%v", wf, hErr, sErr)
	}

	// Unbound triggerPath must fail with VERSION_DRIFT and 0 webhook dispatches.
	badReq := testkit.SampleStartRunRequest(cfg, secrets, "w1", wp.DispatchAsync, json.RawMessage(`{"event":"sample"}`))
	badReq.TriggerPath = "wrong"
	badReq.IdempotencyKey = testIdemKey
	badRes, hErr, sErr := testkit.StartRun(t.Context(), p, badReq, opts)
	if hErr != nil || sErr != nil || badRes.ErrorCode != wp.CodeVersionDrift || posts.Load() != 0 {
		t.Fatalf("unbound webhook was dispatched or not rejected as version_drift: res=%+v posts=%d", badRes, posts.Load())
	}

	// Auto-resolve single bound webhook trigger when triggerPath is omitted.
	okReq := testkit.SampleStartRunRequest(cfg, secrets, "w1", wp.DispatchAsync, json.RawMessage(`{"event":"sample"}`))
	okReq.IdempotencyKey = testIdemKey
	okRes, hErr, sErr := testkit.StartRun(t.Context(), p, okReq, opts)
	if hErr != nil || sErr != nil || okRes.Status != wp.StatusQueued || okRes.ExternalRunID != "exec-test" || posts.Load() != 1 {
		t.Fatalf("bound webhook failed: res=%+v h=%v s=%v posts=%d", okRes, hErr, sErr, posts.Load())
	}
}

func TestN8nListWorkflowsAndListRunsPaginationAndFiltering(t *testing.T) {
	s := newSyntheticServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || r.Header.Get("X-N8N-API-KEY") != testN8nAPIKey || r.Header.Get("X-Aboard-Webhook-Key") != "" {
			t.Errorf("unexpected API request headers")
		}
		switch r.URL.Path {
		case "/tenant/api/v1/workflows":
			switch q.Get("name") {
			case "duplicate":
				fmt.Fprint(w, `{"data":[],"data":[]}`)
				return
			case "redirect":
				http.Redirect(w, r, "/error", http.StatusTemporaryRedirect)
				return
			case "empty":
				fmt.Fprint(w, `{"data":[],"nextCursor":null}`)
				return
			}
			if q.Get("active") != "false" || q.Get("limit") != "2" || q.Get("cursor") != "ABC+/=" || q.Get("name") != "订单 & 复核" {
				t.Errorf("incorrect workflow filters: %s", q.Encode())
			}
			fmt.Fprint(w, `{"data":[{"id":"w1","name":"Example","active":false,"versionId":"draft","activeVersionId":"published","updatedAt":"2026-12-30T11:00:00Z","nodes":[{"parameters":{"value":"private-fixture"}}]}],"nextCursor":"next-page"}`)
		case "/tenant/api/v1/executions":
			if q.Get("workflowId") != "w1" || q.Get("status") != "canceled" || q.Get("includeData") != "false" || q.Get("limit") != "20" {
				t.Errorf("incorrect execution filters: %s", q.Encode())
			}
			fmt.Fprint(w, `{"data":[{"id":"e1","workflowId":"w1","status":"canceled","finished":true,"startedAt":"2026-12-30T12:00:00Z","stoppedAt":"2026-12-30T12:00:05Z","data":{"body":"private-fixture"}}],"nextCursor":"exec-next"}`)
		default:
			http.NotFound(w, r)
		}
	}))

	p := newTestN8nProvider(s)
	cfg, _ := json.Marshal(n8nConfig{BaseURL: s.URL + "/tenant", AllowLoopbackHTTP: true})
	secrets := map[string]string{"apiKey": testN8nAPIKey}
	opts := wp.ExchangeOptions{MaxFrameBytes: maxAdapterFrameBytes, SecretValues: secrets}

	// ListWorkflows valid page.
	lwReq := testkit.SampleListWorkflowsRequest(cfg, secrets)
	lwReq.Limit = 2
	lwReq.Cursor = "ABC+/="
	lwReq.Filters = map[string]string{"active": "false", "name": "订单 & 复核"}
	lwRes, hErr, sErr := testkit.ListWorkflows(t.Context(), p, lwReq, opts)
	if hErr != nil || sErr != nil || len(lwRes.Workflows) != 1 || lwRes.Workflows[0].Version != "published" || lwRes.NextCursor != "next-page" {
		t.Fatalf("unexpected ListWorkflows: res=%+v h=%v s=%v", lwRes, hErr, sErr)
	}
	rawLW, _ := json.Marshal(lwRes)
	if strings.Contains(string(rawLW), "private-fixture") {
		t.Fatalf("private node config leaked in ListWorkflows")
	}

	// ListWorkflows empty page.
	emptyReq := testkit.SampleListWorkflowsRequest(cfg, secrets)
	emptyReq.Filters = map[string]string{"name": "empty"}
	emptyRes, hErr, sErr := testkit.ListWorkflows(t.Context(), p, emptyReq, opts)
	if hErr != nil || sErr != nil || len(emptyRes.Workflows) != 0 {
		t.Fatalf("unexpected empty ListWorkflows: res=%+v h=%v s=%v", emptyRes, hErr, sErr)
	}

	// ListWorkflows rejects duplicate-key JSON and redirects.
	for _, badName := range []string{"duplicate", "redirect"} {
		badReq := testkit.SampleListWorkflowsRequest(cfg, secrets)
		badReq.Filters = map[string]string{"name": badName}
		if _, hErr, _ := testkit.ListWorkflows(t.Context(), p, badReq, opts); hErr == nil {
			t.Fatalf("ListWorkflows(%s) should have failed", badName)
		}
	}

	// ListRuns maps canonical canceled filter + canonical canceled status + RFC3339 timestamps + strips data.
	lrReq := testkit.SampleListRunsRequest(cfg, secrets)
	lrReq.WorkflowRef = "w1"
	lrReq.Status = wp.StatusCanceled
	lrRes, hErr, sErr := testkit.ListRuns(t.Context(), p, lrReq, opts)
	if hErr != nil || sErr != nil || len(lrRes.Runs) != 1 || lrRes.Runs[0].Status != wp.StatusCanceled ||
		lrRes.Runs[0].StartedAt != "2026-12-30T12:00:00Z" || lrRes.Runs[0].FinishedAt != "2026-12-30T12:00:05Z" ||
		lrRes.Runs[0].DurationMS != 5000 || lrRes.NextCursor != "exec-next" {
		t.Fatalf("unexpected ListRuns: res=%+v h=%v s=%v", lrRes, hErr, sErr)
	}
	rawLR, _ := json.Marshal(lrRes)
	if strings.Contains(string(rawLR), "private-fixture") {
		t.Fatalf("private execution data leaked in ListRuns")
	}
}
