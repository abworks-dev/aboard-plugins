package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider/testkit"
	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const testSAGRuntimeToken = "sag-loopback-fixture-runtime-token-9182"

func newSAGWikiMockLoopbackServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(runtimeTokenHeader) != testSAGRuntimeToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"invalid runtime token `+testSAGRuntimeToken+`"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/healthz":
			_, _ = io.WriteString(w, `{"ok":true,"version":"1.0.5"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/datasets":
			_, _ = io.WriteString(w, `{"datasets":[{"id":"wiki-main","name":"Workspace Wiki","description":"Local SAG Wiki index","documentCount":1,"chunkCount":2,"updatedAt":"2026-12-31T00:00:00Z"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/datasets/wiki-main":
			_, _ = io.WriteString(w, `{"dataset":{"id":"wiki-main","name":"Workspace Wiki","description":"Local SAG Wiki index","documentCount":1,"chunkCount":2,"updatedAt":"2026-12-31T00:00:00Z"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/datasets/wiki-main/documents":
			_, _ = io.WriteString(w, `{"documents":[{"id":"doc-wiki-1","title":"Runbook.md","sizeBytes":2048,"chunkCount":2,"version":"v1","contentHash":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","updatedAt":"2026-12-31T00:00:00Z"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/datasets/wiki-main/documents/doc-wiki-1":
			_, _ = io.WriteString(w, `{"document":{"id":"doc-wiki-1","title":"Runbook.md","sizeBytes":2048,"chunkCount":2,"version":"v1","contentHash":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","updatedAt":"2026-12-31T00:00:00Z"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/datasets/wiki-main/documents/doc-wiki-1/chunks":
			_, _ = io.WriteString(w, `{"chunks":[{"id":"chk-wiki-1","heading":"Quickstart","text":"Runbook chapter 1 explains loopback runtime setup.","startLine":10,"endLine":18,"version":"cv1"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/retrieve":
			_, _ = io.WriteString(w, `{"hits":[{"documentId":"doc-wiki-1","chunkId":"chk-wiki-1","title":"Runbook.md","heading":"Quickstart","snippet":"Runbook chapter 1 explains loopback runtime setup.","score":0.95,"sourceVersion":"v1","contentHash":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","startLine":10,"endLine":18}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"not found"}`)
		}
	}))
}

func TestSAGWikiManifestUIAppAndComplianceSuite(t *testing.T) {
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
		t.Fatalf("manifest.json invalid: %v", err)
	}
	uiHTML, err := os.ReadFile(m.UIApp.Entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := sdk.ValidateUIAppHTML(uiHTML, m.UIApp.EffectiveMaxBytes()); err != nil {
		t.Fatalf("ui/index.html invalid: %v", err)
	}

	srv := newSAGWikiMockLoopbackServer(t)
	defer srv.Close()

	validCfg, _ := json.Marshal(sagWikiConfig{EndpointURL: srv.URL, ManagedRuntimeID: "sag-wiki", DefaultDatasetID: "wiki-main"})
	invalidCfg, _ := json.Marshal(sagWikiConfig{EndpointURL: "https://public.example.com"})

	testkit.RunComplianceSuite(t, newSAGWikiProvider(), testkit.ComplianceOptions{
		ValidConfig:   validCfg,
		InvalidConfig: invalidCfg,
		SecretKeys:    []string{"runtimeToken"},
		Secrets:       map[string]string{"runtimeToken": testSAGRuntimeToken},
		DatasetRef:    "wiki-main",
		DocumentID:    "doc-wiki-1",
		ChunkID:       "chk-wiki-1",
		Query:         "loopback runtime",
		TopK:          5,
		ExchangeOptions: kp.ExchangeOptions{
			MaxFrameBytes: maxFrameBytes,
			SecretValues:  map[string]string{"runtimeToken": testSAGRuntimeToken},
		},
	})
}

func TestSAGWikiStrictLoopbackOnlyAndSecretEchoGuard(t *testing.T) {
	p := newSAGWikiProvider()
	secrets := map[string]string{"runtimeToken": testSAGRuntimeToken}

	desc, hErr, sErr := testkit.Describe(t.Context(), p, kp.ExchangeOptions{})
	if hErr != nil || sErr != nil || desc.TopologyMode != kp.TopologyManagedLocal || desc.CitationGuarantee != kp.CitationGuaranteeSnapshotVerifiable {
		t.Fatalf("unexpected Describe: %+v h=%v s=%v", desc, hErr, sErr)
	}

	// Empty endpointUrl is valid offline (Host injects running managed_local endpoint at call time).
	emptyCfg, _ := json.Marshal(sagWikiConfig{ManagedRuntimeID: "sag-wiki"})
	valEmpty, _, _ := testkit.ValidateConnection(t.Context(), p, testkit.SampleValidateConnectionRequest(emptyCfg, []string{"runtimeToken"}, secrets), kp.ExchangeOptions{})
	if !valEmpty.Valid {
		t.Fatalf("expected empty endpointUrl to be accepted offline for managed_local, got %+v", valEmpty)
	}

	// Non-loopback endpoints MUST ALL be rejected (even public HTTPS!).
	for _, badURL := range []string{
		"https://public.example.org",
		"https://10.0.0.5:8080",
		"http://169.254.169.254/latest/meta-data",
		"http://localhost:8080", // DNS name rejected; require literal 127.0.0.1 / ::1
		"https://192.168.1.2:8080",
	} {
		cfg, _ := json.Marshal(sagWikiConfig{EndpointURL: badURL})
		res, _, _ := testkit.ValidateConnection(t.Context(), p, testkit.SampleValidateConnectionRequest(cfg, []string{"runtimeToken"}, secrets), kp.ExchangeOptions{})
		if res.Valid {
			t.Errorf("managed_local accepted non-loopback endpoint %s", badURL)
		}
		_, callErr, _ := testkit.TestConnection(t.Context(), p, testkit.SampleTestConnectionRequest(cfg, secrets), kp.ExchangeOptions{})
		var pe *kp.ProviderError
		if !errors.As(callErr, &pe) || (pe.Code != kp.CodeSSRFBlocked && pe.Code != kp.CodeInvalidInput) {
			t.Errorf("expected SSRF_BLOCKED/INVALID_INPUT for %s, got %v", badURL, callErr)
		}
	}

	// Route-A secret echo redaction on 401: upstream echoes the caller's actual runtimeToken.
	authFailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"rejected credential `+testSAGRuntimeToken+`"}`)
	}))
	defer authFailSrv.Close()
	cfg, _ := json.Marshal(sagWikiConfig{EndpointURL: authFailSrv.URL})
	tc, hErr, sErr := testkit.TestConnection(t.Context(), p, testkit.SampleTestConnectionRequest(cfg, secrets), kp.ExchangeOptions{SecretValues: secrets})
	if hErr != nil || sErr != nil || tc.OK || tc.ErrorCode != kp.CodeAuthFailed {
		t.Fatalf("expected CodeAuthFailed, got tc=%+v h=%v s=%v", tc, hErr, sErr)
	}
	if strings.Contains(tc.ErrorSummary, testSAGRuntimeToken) {
		t.Fatalf("runtimeToken leaked in errorSummary: %q", tc.ErrorSummary)
	}
}
