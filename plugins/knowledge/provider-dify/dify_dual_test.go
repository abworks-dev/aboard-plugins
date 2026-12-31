package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
	kptest "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider/testkit"
	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	wptest "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/testkit"
)

const (
	testDifyDatasetKey  = "fixture-dify-dataset-secret-1122"
	testDifyWorkflowKey = "fixture-dify-workflow-secret-3344"
)

func newDifyDualMockServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		isKnowledgeRoute := strings.HasPrefix(r.URL.Path, "/v1/datasets")
		if isKnowledgeRoute {
			if auth != "Bearer "+testDifyDatasetKey {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"message":"dataset key required"}`)
				return
			}
			handleDifyKnowledgeMock(w, r)
			return
		}
		if auth != "Bearer "+testDifyWorkflowKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"workflow key required"}`)
			return
		}
		handleDifyWorkflowMock(w, r)
	}))
}

func handleDifyKnowledgeMock(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/datasets":
		_, _ = io.WriteString(w, `{"data":[{"id":"ds-dify-1","name":"Product KB","description":"Dify knowledge base","indexing_technique":"high_quality","embedding_model":"text-embedding-3-small","document_count":1,"word_count":420,"updated_at":1735560000}],"total":1,"has_more":false,"page":1,"limit":20}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/datasets":
		_, _ = io.WriteString(w, `{"id":"ds-dify-new","name":"Compliance Dataset"}`)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/datasets/ds-dify-1":
		_, _ = io.WriteString(w, `{"id":"ds-dify-1","name":"Product KB","description":"Dify knowledge base","indexing_technique":"high_quality","doc_form":"text_model","embedding_model":"text-embedding-3-small","document_count":1,"word_count":420,"updated_at":1735560000,"retrieval_model_dict":{"search_method":"hybrid_search","api_key":"`+testDifyDatasetKey+`"}}`)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/datasets/ds-dify-1/documents":
		_, _ = io.WriteString(w, `{"data":[{"id":"doc-dify-1","name":"handbook.md","tokens":120,"indexing_status":"completed","enabled":true,"batch":"batch-1","created_at":1735560000}],"total":1,"has_more":false}`)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/datasets/ds-dify-1/documents/doc-dify-1":
		_, _ = io.WriteString(w, `{"id":"doc-dify-1","name":"handbook.md","segment_count":2,"indexing_status":"completed","enabled":true,"batch":"batch-1","updated_at":1735560010}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/datasets/ds-dify-1/document/create-by-text":
		_, _ = io.WriteString(w, `{"document":{"id":"doc-dify-1","name":"guide.md","indexing_status":"waiting"},"batch":"batch-1"}`)
	case r.Method == http.MethodPatch && r.URL.Path == "/v1/datasets/ds-dify-1/documents/status/enable":
		_, _ = io.WriteString(w, `{"result":"success"}`)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/datasets/ds-dify-1/documents/batch-1/indexing-status":
		_, _ = io.WriteString(w, `{"data":[{"id":"doc-dify-1","indexing_status":"completed","completed_segments":2,"total_segments":2}]}`)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/datasets/ds-dify-1/documents/doc-dify-1/segments":
		_, _ = io.WriteString(w, `{"data":[{"id":"seg-1","content":"Dify hybrid retrieval segment.","position":1,"enabled":true,"keywords":["dify"],"index_node_hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}]}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/datasets/ds-dify-1/documents/doc-dify-1/segments/seg-1":
		_, _ = io.WriteString(w, `{"data":{"id":"seg-1","index_node_hash":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"}}`)
	case r.Method == http.MethodDelete && r.URL.Path == "/v1/datasets/ds-dify-1/documents/doc-dify-1":
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/datasets/ds-dify-1/retrieve":
		_, _ = io.WriteString(w, `{"records":[{"score":0.88,"segment":{"id":"seg-1","document_id":"doc-dify-1","content":"Dify hybrid retrieval segment.","index_node_hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","document":{"id":"doc-dify-1","name":"handbook.md","batch":"batch-1"}}}]}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func handleDifyWorkflowMock(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/info":
		_, _ = io.WriteString(w, `{"name":"RAG QA Flow","description":"Dual-domain Dify workflow","mode":"workflow","workflow_id":"wf-v1"}`)
	case "GET /v1/parameters":
		_, _ = io.WriteString(w, `{"user_input_form":[{"text-input":{"label":"Question","variable":"question","required":true}}]}`)
	case "POST /v1/workflows/run":
		if r.Header.Get("Accept") == "text/event-stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintln(w, `data: {"event":"workflow_started","workflow_run_id":"run-stream-1","task_id":"task-stream-1","data":{"id":"run-stream-1","workflow_id":"wf-v1"}}`)
			_, _ = fmt.Fprintln(w)
			_, _ = fmt.Fprintln(w, `data: {"event":"workflow_finished","workflow_run_id":"run-stream-1","task_id":"task-stream-1","data":{"id":"run-stream-1","workflow_id":"wf-v1","status":"succeeded","outputs":{"answer":"streamed-ok"}}}`)
			_, _ = fmt.Fprintln(w)
			return
		}
		_, _ = io.WriteString(w, `{"task_id":"task-1","workflow_run_id":"run-1","data":{"id":"run-1","workflow_id":"wf-v1","status":"succeeded","outputs":{"answer":"ok"}}}`)
	case "GET /v1/workflows/run/run-1":
		_, _ = io.WriteString(w, `{"id":"run-1","workflow_id":"wf-v1","status":"succeeded","outputs":{"answer":"ok"}}`)
	case "GET /v1/workflows/logs":
		_, _ = io.WriteString(w, `{"data":[{"id":"log-1","workflow_run":{"id":"run-1","status":"succeeded","version":"wf-v1","created_at":1735560000,"finished_at":1735560002,"elapsed_time":2.0}}],"has_more":false}`)
	case "POST /v1/workflows/tasks/task-1/stop":
		_, _ = io.WriteString(w, `{"result":"success"}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestDifyDualDomainManifestAndComplianceSuites(t *testing.T) {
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
		t.Fatalf("dual-domain manifest.json validation failed: %v", err)
	}
	if len(m.Domains) != 2 || m.Domains[0].Contract != kp.Contract || m.Domains[1].Contract != wp.Contract {
		t.Fatalf("expected dual-domain manifest (knowledge.provider + workflow.provider), got %+v", m.Domains)
	}

	srv := newDifyDualMockServer(t)
	defer srv.Close()

	cfgKB, _ := json.Marshal(difyKnowledgeConfig{BaseURL: srv.URL + "/v1", AllowLoopbackHTTP: true, DefaultDatasetID: "ds-dify-1"})
	badCfgKB, _ := json.Marshal(difyKnowledgeConfig{BaseURL: "https://api.dify.ai/missing-version", AllowLoopbackHTTP: false})
	kptest.RunComplianceSuite(t, newDifyKnowledgeProvider(), kptest.ComplianceOptions{
		ValidConfig:   cfgKB,
		InvalidConfig: badCfgKB,
		SecretKeys:    []string{"datasetApiKey"},
		Secrets:       map[string]string{"datasetApiKey": testDifyDatasetKey},
		DatasetRef:    "ds-dify-1",
		DocumentID:    "doc-dify-1",
		ChunkID:       "seg-1",
		Query:         "hybrid retrieval",
		TopK:          3,
		ExchangeOptions: kp.ExchangeOptions{
			MaxFrameBytes: maxFrameBytes,
			SecretValues:  map[string]string{"datasetApiKey": testDifyDatasetKey},
		},
	})

	cfgWF, _ := json.Marshal(difyWorkflowConfig{BaseURL: srv.URL + "/v1", AllowLoopbackHTTP: true})
	badCfgWF, _ := json.Marshal(difyWorkflowConfig{BaseURL: "https://api.dify.ai/wrong", AllowLoopbackHTTP: false})
	wptest.RunComplianceSuite(t, newDifyWorkflowProvider(), wptest.ComplianceOptions{
		ValidConfig:     cfgWF,
		InvalidConfig:   badCfgWF,
		SecretKeys:      []string{"workflowApiKey"},
		Secrets:         map[string]string{"workflowApiKey": testDifyWorkflowKey},
		WorkflowRef:     "default",
		Inputs:          json.RawMessage(`{"question":"hello"}`),
		Dispatch:        wp.DispatchSync,
		ExchangeOptions: wp.ExchangeOptions{MaxFrameBytes: maxFrameBytes, SecretValues: map[string]string{"workflowApiKey": testDifyWorkflowKey}},
	})
}

func runDualEntrypoint[T any](
	ctx context.Context,
	kb kp.Provider,
	wf wp.Provider,
	call func(context.Context, io.Reader, io.Writer) (T, error),
) (T, error, error) {
	hostToWorker, hostWriter := io.Pipe()
	hostReader, workerToHost := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := serveDualDomain(ctx, hostToWorker, workerToHost, kb, wf, maxFrameBytes)
		_ = hostToWorker.CloseWithError(err)
		_ = workerToHost.CloseWithError(err)
		done <- err
	}()
	res, hErr := call(ctx, hostReader, hostWriter)
	_ = hostWriter.CloseWithError(hErr)
	_ = hostReader.CloseWithError(hErr)
	return res, hErr, <-done
}

func TestSingleEntrypointServesBothDomainsAndIsolatesSecrets(t *testing.T) {
	srv := newDifyDualMockServer(t)
	defer srv.Close()

	kb := newDifyKnowledgeProvider()
	wf := newDifyWorkflowProvider()
	cfg, _ := json.Marshal(difyKnowledgeConfig{BaseURL: srv.URL + "/v1", AllowLoopbackHTTP: true})
	wfCfg, _ := json.Marshal(difyWorkflowConfig{BaseURL: srv.URL + "/v1", AllowLoopbackHTTP: true})

	// 1. Knowledge domain frame through serveDualDomain.
	retRes, hErr, sErr := runDualEntrypoint(t.Context(), kb, wf, func(ctx context.Context, r io.Reader, w io.Writer) (kp.RetrieveResult, error) {
		return kp.ExchangeRetrieve(ctx, r, w, kptest.DefaultOperationID, kptest.SampleRetrieveRequest(cfg, map[string]string{"datasetApiKey": testDifyDatasetKey}, "ds-dify-1", "hybrid", 3), kp.ExchangeOptions{MaxFrameBytes: maxFrameBytes})
	})
	if hErr != nil || sErr != nil || len(retRes.Hits) != 1 || retRes.Hits[0].CitationTrust != kp.CitationTrustSnapshotVerifiable {
		t.Fatalf("dual entrypoint knowledge retrieve failed: res=%+v h=%v s=%v", retRes, hErr, sErr)
	}

	// 2. Workflow domain streaming frame through the EXACT SAME serveDualDomain entrypoint.
	var mu sync.Mutex
	var wfProg int
	runRes, hErr, sErr := runDualEntrypoint(t.Context(), kb, wf, func(ctx context.Context, r io.Reader, w io.Writer) (wp.RunReceipt, error) {
		req := wptest.SampleStartRunRequest(wfCfg, map[string]string{"workflowApiKey": testDifyWorkflowKey}, "default", wp.DispatchStream, json.RawMessage(`{"question":"hi"}`))
		return wp.ExchangeStartRun(ctx, r, w, wptest.DefaultOperationID, req, wp.ExchangeOptions{
			MaxFrameBytes: maxFrameBytes,
			OnProgress: func(wp.ProgressEvent) {
				mu.Lock()
				wfProg++
				mu.Unlock()
			},
		})
	})
	if hErr != nil || sErr != nil || runRes.Status != wp.StatusSucceeded || !strings.Contains(string(runRes.Outputs), "streamed-ok") {
		t.Fatalf("dual entrypoint workflow stream failed: res=%+v h=%v s=%v", runRes, hErr, sErr)
	}
	if wfProg < 2 {
		t.Fatalf("expected streaming progress events on workflow domain, got %d", wfProg)
	}

	// 3. Unknown protocol frame fails closed on serveDualDomain.
	_, _, badServeErr := runDualEntrypoint(t.Context(), kb, wf, func(_ context.Context, _ io.Reader, w io.Writer) (struct{}, error) {
		body := []byte(`{"protocol":"aboard.unknown/9","direction":"host","sequence":1,"kind":"hello"}`)
		var hdr [4]byte
		binary.BigEndian.PutUint32(hdr[:], uint32(len(body)))
		_, _ = w.Write(hdr[:])
		_, _ = w.Write(body)
		return struct{}{}, nil
	})
	if !errors.Is(badServeErr, kp.ErrProtocol) {
		t.Fatalf("expected unknown protocol to fail closed with ErrProtocol, got %v", badServeErr)
	}

	// 4. D4 Secret Isolation: workflowApiKey cannot unlock knowledge domain, and datasetApiKey cannot unlock workflow domain!
	kbWrongSecret, h1, s1 := kptest.ValidateConnection(t.Context(), kb, kptest.SampleValidateConnectionRequest(cfg, []string{"workflowApiKey"}, map[string]string{"workflowApiKey": testDifyWorkflowKey}), kp.ExchangeOptions{})
	if h1 != nil || s1 != nil || kbWrongSecret.Valid {
		t.Fatalf("D4 violation: knowledge domain accepted workflowApiKey: %+v h=%v s=%v", kbWrongSecret, h1, s1)
	}
	_, kbAuthErr, _ := kptest.TestConnection(t.Context(), kb, kptest.SampleTestConnectionRequest(cfg, map[string]string{"workflowApiKey": testDifyWorkflowKey}), kp.ExchangeOptions{})
	var kpErr *kp.ProviderError
	if !errors.As(kbAuthErr, &kpErr) || kpErr.Code != kp.CodeAuthFailed {
		t.Fatalf("D4 violation: knowledge domain did not reject missing datasetApiKey with AUTH_FAILED, got %v", kbAuthErr)
	}

	wfWrongSecret, h2, s2 := wptest.ValidateConnection(t.Context(), wf, wptest.SampleValidateConnectionRequest(wfCfg, []string{"datasetApiKey"}, map[string]string{"datasetApiKey": testDifyDatasetKey}), wp.ExchangeOptions{})
	if h2 != nil || s2 != nil || wfWrongSecret.Valid {
		t.Fatalf("D4 violation: workflow domain accepted datasetApiKey: %+v h=%v s=%v", wfWrongSecret, h2, s2)
	}
	_, wfAuthErr, _ := wptest.TestConnection(t.Context(), wf, wptest.SampleTestConnectionRequest(wfCfg, map[string]string{"datasetApiKey": testDifyDatasetKey}), wp.ExchangeOptions{})
	var wpErr *wp.ProviderError
	if !errors.As(wfAuthErr, &wpErr) || wpErr.Code != wp.CodeAuthFailed {
		t.Fatalf("D4 violation: workflow domain did not reject missing workflowApiKey with AUTH_FAILED, got %v", wfAuthErr)
	}

	// 5. ExportPipelineDSL strips embedded secret.
	dsl, h3, s3 := kptest.ExportPipelineDSL(t.Context(), kb, kptest.SampleExportPipelineDSLRequest(cfg, map[string]string{"datasetApiKey": testDifyDatasetKey}, "ds-dify-1"), kp.ExchangeOptions{MaxFrameBytes: maxFrameBytes})
	if h3 != nil || s3 != nil || !dsl.CredentialsStripped || strings.Contains(dsl.DSLJSON, testDifyDatasetKey) {
		t.Fatalf("Dify ExportPipelineDSL failed or leaked secret: dsl=%+v h=%v s=%v", dsl, h3, s3)
	}
}

func TestDifyDualC07AmbiguousFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"message":"gateway failed `+testDifyDatasetKey+` `+testDifyWorkflowKey+`"}`)
	}))
	defer srv.Close()

	kbCfg, _ := json.Marshal(difyKnowledgeConfig{BaseURL: srv.URL + "/v1", AllowLoopbackHTTP: true})
	kbSecrets := map[string]string{"datasetApiKey": testDifyDatasetKey}
	ingRes, h1, s1 := kptest.IngestDocument(t.Context(), newDifyKnowledgeProvider(), kptest.SampleIngestDocumentRequest(kbCfg, kbSecrets, "ds-1", "Doc", "body"), kp.ExchangeOptions{MaxFrameBytes: maxFrameBytes, SecretValues: kbSecrets})
	if h1 != nil || s1 != nil || ingRes.Status != kp.StatusUnknown || ingRes.Retryable || strings.Contains(ingRes.ErrorSummary, testDifyDatasetKey) {
		t.Fatalf("knowledge C-07 unknown violation: %+v h=%v s=%v", ingRes, h1, s1)
	}

	wfCfg, _ := json.Marshal(difyWorkflowConfig{BaseURL: srv.URL + "/v1", AllowLoopbackHTTP: true})
	wfSecrets := map[string]string{"workflowApiKey": testDifyWorkflowKey}
	runRes, h2, s2 := wptest.StartRun(t.Context(), newDifyWorkflowProvider(), wptest.SampleStartRunRequest(wfCfg, wfSecrets, "default", wp.DispatchSync, json.RawMessage(`{}`)), wp.ExchangeOptions{MaxFrameBytes: maxFrameBytes, SecretValues: wfSecrets})
	if h2 != nil || s2 != nil || runRes.Status != wp.StatusUnknown || runRes.Retryable || strings.Contains(runRes.ErrorSummary, testDifyWorkflowKey) {
		t.Fatalf("workflow C-07 unknown violation: %+v h=%v s=%v", runRes, h2, s2)
	}

	// DNS rebinding SSRF block on both knowledge and workflow domains.
	rebindKB := newDifyKnowledgeProvider()
	rebindKB.lookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
	}
	rebindCfg, _ := json.Marshal(difyKnowledgeConfig{BaseURL: "https://rebind.example.org/v1", AllowLoopbackHTTP: true})
	_, kbRebindErr, _ := kptest.TestConnection(t.Context(), rebindKB, kptest.SampleTestConnectionRequest(rebindCfg, kbSecrets), kp.ExchangeOptions{})
	var kpErr *kp.ProviderError
	if !errors.As(kbRebindErr, &kpErr) || kpErr.Code != kp.CodeSSRFBlocked {
		t.Fatalf("expected SSRF_BLOCKED on knowledge DNS rebinding, got %v", kbRebindErr)
	}

	rebindWF := newDifyWorkflowProvider()
	rebindWF.lookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
	}
	rebindWFCfg, _ := json.Marshal(difyWorkflowConfig{BaseURL: "https://rebind.example.org/v1", AllowLoopbackHTTP: true})
	_, wfRebindErr, _ := wptest.TestConnection(t.Context(), rebindWF, wptest.SampleTestConnectionRequest(rebindWFCfg, wfSecrets), wp.ExchangeOptions{})
	var wpErr *wp.ProviderError
	if !errors.As(wfRebindErr, &wpErr) || wpErr.Code != wp.CodeSSRFBlocked {
		t.Fatalf("expected SSRF_BLOCKED on workflow DNS rebinding, got %v", wfRebindErr)
	}
}
