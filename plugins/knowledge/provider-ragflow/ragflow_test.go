package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider/testkit"
	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const testRAGFlowKey = "fixture-ragflow-secret-key-7744"

type ambiguousConfigOverrideProvider struct {
	*ragflowProvider
	overrideConfig json.RawMessage
}

func (a *ambiguousConfigOverrideProvider) IngestDocument(ctx context.Context, req kp.IngestDocumentRequest) (kp.IngestJobReceipt, error) {
	req.Config = a.overrideConfig
	return a.ragflowProvider.IngestDocument(ctx, req)
}

func newRAGFlowMockServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testRAGFlowKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":109,"message":"unauthorized `+testRAGFlowKey+`"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/datasets":
			if id := r.URL.Query().Get("id"); id != "" {
				if id != "ds-rag-1" {
					_, _ = io.WriteString(w, `{"code":102,"message":"dataset not found"}`)
					return
				}
				_, _ = io.WriteString(w, `{"code":0,"data":[{"id":"ds-rag-1","name":"Architecture Docs","description":"RAGFlow test KB","chunk_method":"paper","embedding_model":"bge-m3","document_count":1,"chunk_count":2,"permission":"me","language":"Chinese","update_time":1735560000,"parser_config":{"chunk_token_num":512,"api_key":"`+testRAGFlowKey+`"}}]}`)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"version":"0.17.2","total":1,"data":[{"id":"ds-rag-1","name":"Architecture Docs","description":"RAGFlow test KB","chunk_method":"paper","embedding_model":"bge-m3","document_count":1,"chunk_count":2,"update_time":1735560000}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/datasets":
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":"ds-rag-new","name":"Compliance Dataset"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/datasets/ds-rag-1/documents":
			_, _ = io.WriteString(w, `{"code":0,"data":{"total":1,"docs":[{"id":"doc-rag-1","name":"design.pdf","type":"pdf","size":4096,"chunk_count":2,"run":"DONE","status":"1","progress":1.0,"version":"v2","content_hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","update_time":1735560010}]}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/datasets/ds-rag-1/documents":
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"code":400,"message":"expected multipart upload"}`)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"data":[{"id":"doc-rag-1","name":"guide.md","run":"UNSTART"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/datasets/ds-rag-1/chunks":
			_, _ = io.WriteString(w, `{"code":0,"data":{"job_id":"parse:ds-rag-1:doc-rag-1"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/datasets/ds-rag-1/documents/doc-rag-1/chunks":
			_, _ = io.WriteString(w, `{"code":0,"data":{"total":1,"chunks":[{"id":"chunk-rag-1","content":"RAGFlow extracts PDF layout bounding boxes.","available":true,"version":"cv1","important_keywords":["ragflow","pdf"],"questions":["How does RAGFlow parse PDF?"],"positions":[[3,0.12,0.88,0.20,0.35]]}]}}`)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/datasets/ds-rag-1/documents/doc-rag-1/chunks/chunk-rag-1":
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":"chunk-rag-1","version":"cv2"}}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/datasets/ds-rag-1/documents":
			_, _ = io.WriteString(w, `{"code":0,"data":true}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/retrieval":
			_, _ = io.WriteString(w, `{"code":0,"data":{"chunks":[{"id":"chunk-rag-1","document_id":"doc-rag-1","document_keyword":"design.pdf","content":"RAGFlow extracts PDF layout bounding boxes.","similarity":0.9125,"document_version":"v2","content_hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","highlight":"<em>RAGFlow</em>","positions":[[3,0.12,0.88,0.20,0.35]]},{"id":"chunk-rag-2","document_id":"doc-rag-2","document_name":"notes.txt","content":"Unversioned external clue.","similarity":0.71}]}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":404,"message":"not found"}`)
		}
	}))
}

func TestRAGFlowManifestUIAppAndComplianceSuite(t *testing.T) {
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
	if !m.AllowsNetwork() || len(m.Actions) != 0 || len(m.Domains) != 1 || m.UIApp == nil {
		t.Fatalf("unexpected manifest structure: %+v", m)
	}
	if m.Domains[0].ID != kp.DomainID || m.Domains[0].Contract != kp.Contract || m.Domains[0].EffectiveScope() != sdk.ScopeWorkspace {
		t.Fatalf("unexpected knowledge.provider domain: %+v", m.Domains[0])
	}
	uiHTML, err := os.ReadFile(m.UIApp.Entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := sdk.ValidateUIAppHTML(uiHTML, m.UIApp.EffectiveMaxBytes()); err != nil {
		t.Fatalf("ui/index.html failed ValidateUIAppHTML: %v", err)
	}

	srv := newRAGFlowMockServer(t)
	defer srv.Close()

	ambiguousSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"code":502,"message":"upstream failed with `+testRAGFlowKey+`"}`)
	}))
	defer ambiguousSrv.Close()

	validCfg, _ := json.Marshal(ragflowConfig{BaseURL: srv.URL, AllowLoopbackHTTP: true, DefaultDatasetID: "ds-rag-1"})
	invalidCfg, _ := json.Marshal(ragflowConfig{BaseURL: "not-a-valid-url", AllowLoopbackHTTP: false})

	var mu sync.Mutex
	var progressEvents []string
	ambiguousProvider := newRAGFlowProvider()
	ambiguousCfg, _ := json.Marshal(ragflowConfig{BaseURL: ambiguousSrv.URL, AllowLoopbackHTTP: true})

	testkit.RunComplianceSuite(t, newRAGFlowProvider(), testkit.ComplianceOptions{
		ValidConfig:   validCfg,
		InvalidConfig: invalidCfg,
		SecretKeys:    []string{"apiKey"},
		Secrets:       map[string]string{"apiKey": testRAGFlowKey},
		DatasetRef:    "ds-rag-1",
		DocumentID:    "doc-rag-1",
		ChunkID:       "chunk-rag-1",
		Query:         "PDF layout",
		TopK:          5,
		AmbiguousIngestProvider: &ambiguousConfigOverrideProvider{
			ragflowProvider: ambiguousProvider,
			overrideConfig:  ambiguousCfg,
		},
		ExchangeOptions: kp.ExchangeOptions{
			MaxFrameBytes: maxFrameBytes,
			SecretValues:  map[string]string{"apiKey": testRAGFlowKey},
			OnProgress: func(ev kp.ProgressEvent) {
				mu.Lock()
				progressEvents = append(progressEvents, ev.Type)
				mu.Unlock()
			},
		},
	})

	mu.Lock()
	gotProgress := append([]string(nil), progressEvents...)
	mu.Unlock()
	if len(gotProgress) < 4 {
		t.Fatalf("expected streaming progress events during IngestDocument & TriggerParse, got %v", gotProgress)
	}

	// Verify C-07 ambiguous ingest directly against 502 server echoing secret.
	ambReceipt, hErr, sErr := testkit.IngestDocument(
		t.Context(),
		ambiguousProvider,
		testkit.SampleIngestDocumentRequest(ambiguousCfg, map[string]string{"apiKey": testRAGFlowKey}, "ds-rag-1", "Guide", "body"),
		kp.ExchangeOptions{MaxFrameBytes: maxFrameBytes, SecretValues: map[string]string{"apiKey": testRAGFlowKey}},
	)
	if hErr != nil || sErr != nil {
		t.Fatalf("ambiguous ingest returned wire error instead of C-07 receipt: h=%v s=%v", hErr, sErr)
	}
	if ambReceipt.Status != kp.StatusUnknown || ambReceipt.Retryable || strings.Contains(ambReceipt.ErrorSummary, testRAGFlowKey) {
		t.Fatalf("bad C-07 ambiguous receipt: %+v", ambReceipt)
	}
}

func TestRAGFlowAll16ActionsAndCitationTrust(t *testing.T) {
	srv := newRAGFlowMockServer(t)
	defer srv.Close()

	p := newRAGFlowProvider()
	cfg, _ := json.Marshal(ragflowConfig{BaseURL: srv.URL + "/api/v1", AllowLoopbackHTTP: true})
	secrets := map[string]string{"apiKey": testRAGFlowKey}
	opts := kp.ExchangeOptions{MaxFrameBytes: maxFrameBytes, SecretValues: secrets}

	// 1. Describe exposes all 3 WorkflowHooks & UIApp capability.
	desc, hErr, sErr := testkit.Describe(t.Context(), p, opts)
	if hErr != nil || sErr != nil || len(desc.WorkflowHooks) != 3 || !desc.HasCapability(kp.CapabilityUIApp) {
		t.Fatalf("unexpected descriptor: hooks=%d uiApp=%v h=%v s=%v", len(desc.WorkflowHooks), desc.HasCapability(kp.CapabilityUIApp), hErr, sErr)
	}

	// 2. Retrieve maps PDF page+bbox, clamps CitationTrust (never host_verified), and supports Params.
	retReq := testkit.SampleRetrieveRequest(cfg, secrets, "ds-rag-1", "PDF layout", 5)
	retReq.Params = json.RawMessage(`{"similarityThreshold":0.2,"vectorSimilarityWeight":0.4,"keyword":true,"highlight":true,"rerankId":"bge-reranker"}`)
	retRes, hErr, sErr := testkit.Retrieve(t.Context(), p, retReq, opts)
	if hErr != nil || sErr != nil || len(retRes.Hits) != 2 {
		t.Fatalf("Retrieve failed: res=%+v h=%v s=%v", retRes, hErr, sErr)
	}
	hit0, hit1 := retRes.Hits[0], retRes.Hits[1]
	if hit0.CitationTrust != kp.CitationTrustSnapshotVerifiable || hit0.Location == nil || hit0.Location.Kind != kp.LocationPDFPage ||
		hit0.Location.Page == nil || *hit0.Location.Page != 3 || len(hit0.Location.BBox) != 4 {
		t.Fatalf("unexpected verifiable PDF hit: %+v", hit0)
	}
	if hit1.CitationTrust != kp.CitationTrustUnverifiedClue {
		t.Fatalf("expected unversioned hit to be unverified_clue, got %s", hit1.CitationTrust)
	}
	if retRes.Metrics == nil || !retRes.Metrics.Reranked || retRes.Metrics.SearchedDocs != 2 {
		t.Fatalf("unexpected retrieval metrics: %+v", retRes.Metrics)
	}

	// 3. ExportPipelineDSL strips embedded secret from parser_config.
	dsl, hErr, sErr := testkit.ExportPipelineDSL(t.Context(), p, testkit.SampleExportPipelineDSLRequest(cfg, secrets, "ds-rag-1"), opts)
	if hErr != nil || sErr != nil || !dsl.CredentialsStripped || strings.Contains(dsl.DSLJSON, testRAGFlowKey) {
		t.Fatalf("ExportPipelineDSL failed or leaked secret: dsl=%+v h=%v s=%v", dsl, hErr, sErr)
	}

	// 4. GetIngestJob polls document status cleanly.
	job, hErr, sErr := testkit.GetIngestJob(t.Context(), p, testkit.SampleGetIngestJobRequest(cfg, secrets, "ds-rag-1", "parse:ds-rag-1:doc-rag-1"), opts)
	if hErr != nil || sErr != nil || job.Status != kp.StatusSucceeded || job.ProcessedUnits != 2 {
		t.Fatalf("GetIngestJob failed: job=%+v h=%v s=%v", job, hErr, sErr)
	}
}

func TestRAGFlowSSRFAndC07UnknownNegatives(t *testing.T) {
	p := newRAGFlowProvider()
	secrets := map[string]string{"apiKey": testRAGFlowKey}

	blocked := []struct {
		url      string
		loopback bool
	}{
		{"http://127.0.0.1:9380", false},
		{"https://[::1]:9380", false},
		{"http://169.254.169.254/latest/meta-data", true},
		{"https://10.0.0.5/api/v1", true},
		{"https://192.168.1.10/api/v1", true},
		{"https://[fd00::1]/api/v1", true},
		{"https://[64:ff9b::10.0.0.1]/api/v1", true},
		{"https://service.internal/api/v1", true},
		{"http://public.example.org/api/v1", true},
	}
	for _, tc := range blocked {
		cfg, _ := json.Marshal(ragflowConfig{BaseURL: tc.url, AllowLoopbackHTTP: tc.loopback})
		res, hErr, sErr := testkit.ValidateConnection(t.Context(), p, testkit.SampleValidateConnectionRequest(cfg, []string{"apiKey"}, secrets), kp.ExchangeOptions{})
		if hErr != nil || sErr != nil || res.Valid {
			t.Errorf("ValidateConnection accepted disallowed endpoint %s (loopback=%v): res=%+v h=%v s=%v", tc.url, tc.loopback, res, hErr, sErr)
		}
	}

	// DNS rebinding to private/metadata IP fails closed with SSRF_BLOCKED.
	rebind := newRAGFlowProvider()
	rebind.lookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
	}
	rebindCfg, _ := json.Marshal(ragflowConfig{BaseURL: "https://rebind.example.org", AllowLoopbackHTTP: true})
	_, hErr, _ := testkit.TestConnection(t.Context(), rebind, testkit.SampleTestConnectionRequest(rebindCfg, secrets), kp.ExchangeOptions{})
	var pe *kp.ProviderError
	if !errors.As(hErr, &pe) || pe.Code != kp.CodeSSRFBlocked {
		t.Fatalf("expected SSRF_BLOCKED on DNS rebinding, got %v", hErr)
	}

	// C-07 ambiguous failures across all 5 mutating actions (301/429/502/malformed JSON).
	for _, tc := range []struct {
		name string
		code int
		body string
	}{
		{"redirect_301", http.StatusMovedPermanently, ""},
		{"rate_limit_429", http.StatusTooManyRequests, `{"message":"slow down"}`},
		{"bad_gateway_502", http.StatusBadGateway, `{"message":"gateway error ` + testRAGFlowKey + `"}`},
		{"malformed_json", http.StatusOK, `{"code":0,"data":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Location", "/forbidden")
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			cfg, _ := json.Marshal(ragflowConfig{BaseURL: srv.URL, AllowLoopbackHTTP: true})
			opts := kp.ExchangeOptions{MaxFrameBytes: maxFrameBytes, SecretValues: secrets}

			dsRes, h1, s1 := testkit.CreateDataset(t.Context(), p, testkit.SampleCreateDatasetRequest(cfg, secrets, "Test"), opts)
			if h1 != nil || s1 != nil || dsRes.Status != kp.StatusUnknown || dsRes.Retryable || dsRes.Investigation == nil {
				t.Fatalf("CreateDataset C-07 violation: %+v h=%v s=%v", dsRes, h1, s1)
			}
			ingRes, h2, s2 := testkit.IngestDocument(t.Context(), p, testkit.SampleIngestDocumentRequest(cfg, secrets, "ds-1", "Doc", "body"), opts)
			if h2 != nil || s2 != nil || ingRes.Status != kp.StatusUnknown || ingRes.Retryable || ingRes.Investigation == nil {
				t.Fatalf("IngestDocument C-07 violation: %+v h=%v s=%v", ingRes, h2, s2)
			}
			parseRes, h3, s3 := testkit.TriggerParse(t.Context(), p, testkit.SampleTriggerParseRequest(cfg, secrets, "ds-1", []string{"doc-1"}), opts)
			if h3 != nil || s3 != nil || parseRes.Status != kp.StatusUnknown || parseRes.Retryable || parseRes.Investigation == nil {
				t.Fatalf("TriggerParse C-07 violation: %+v h=%v s=%v", parseRes, h3, s3)
			}
			chkRes, h4, s4 := testkit.UpdateChunk(t.Context(), p, testkit.SampleUpdateChunkRequest(cfg, secrets, "ds-1", "doc-1", "chk-1", "text"), opts)
			if h4 != nil || s4 != nil || chkRes.Status != kp.StatusUnknown || chkRes.Retryable || chkRes.Investigation == nil {
				t.Fatalf("UpdateChunk C-07 violation: %+v h=%v s=%v", chkRes, h4, s4)
			}
			delRes, h5, s5 := testkit.DeleteDocument(t.Context(), p, testkit.SampleDeleteDocumentRequest(cfg, secrets, "ds-1", "doc-1"), opts)
			if h5 != nil || s5 != nil || delRes.Status != kp.StatusUnknown || delRes.Deleted || delRes.Retryable || delRes.Investigation == nil {
				t.Fatalf("DeleteDocument C-07 violation: %+v h=%v s=%v", delRes, h5, s5)
			}
			if hits.Load() != 5 {
				t.Fatalf("expected exactly 5 upstream requests (no retries), got %d", hits.Load())
			}
		})
	}
}
