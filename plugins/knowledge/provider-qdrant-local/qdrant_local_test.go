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

const testQdrantToken = "qdrant-loopback-fixture-api-key-5510"

func newQdrantMockLoopbackServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(runtimeTokenHeader) != testQdrantToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"status":{"error":"unauthorized `+testQdrantToken+`"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/healthz":
			_, _ = io.WriteString(w, `{"title":"qdrant","version":"1.13.4"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/collections":
			_, _ = io.WriteString(w, `{"result":{"collections":[{"name":"workspace_kb","description":"Local Qdrant vectors","points_count":2}]}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/collections/workspace_kb":
			_, _ = io.WriteString(w, `{"result":{"status":"green","points_count":2}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/collections/workspace_kb/points/scroll":
			_, _ = io.WriteString(w, `{"result":{"points":[{"id":"pt-1","payload":{"document_id":"doc-qd-1","title":"VectorGuide.md","text":"Qdrant runs isolated on loopback 127.0.0.1.","source_version":"v1","content_hash":"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"}}]}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/collections/workspace_kb/points/query":
			_, _ = io.WriteString(w, `{"result":{"points":[{"id":"pt-1","score":0.93,"payload":{"document_id":"doc-qd-1","title":"VectorGuide.md","text":"Qdrant runs isolated on loopback 127.0.0.1.","source_version":"v1","content_hash":"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"}}]}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"status":{"error":"not found"}}`)
		}
	}))
}

func TestQdrantLocalManifestAndComplianceSuite(t *testing.T) {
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

	srv := newQdrantMockLoopbackServer(t)
	defer srv.Close()

	validCfg, _ := json.Marshal(qdrantLocalConfig{EndpointURL: srv.URL, ManagedRuntimeID: "qdrant-local", DefaultDatasetID: "workspace_kb"})
	invalidCfg, _ := json.Marshal(qdrantLocalConfig{EndpointURL: "https://qdrant.public.example"})

	testkit.RunComplianceSuite(t, newQdrantLocalProvider(), testkit.ComplianceOptions{
		ValidConfig:   validCfg,
		InvalidConfig: invalidCfg,
		SecretKeys:    []string{"runtimeToken"},
		Secrets:       map[string]string{"runtimeToken": testQdrantToken},
		DatasetRef:    "workspace_kb",
		DocumentID:    "doc-qd-1",
		ChunkID:       "pt-1",
		Query:         "loopback",
		TopK:          5,
		ExchangeOptions: kp.ExchangeOptions{
			MaxFrameBytes: maxFrameBytes,
			SecretValues:  map[string]string{"runtimeToken": testQdrantToken},
		},
	})
}

func TestQdrantLocalLoopbackOnlyAndSecretEchoGuard(t *testing.T) {
	p := newQdrantLocalProvider()
	secrets := map[string]string{"runtimeToken": testQdrantToken}

	desc, hErr, sErr := testkit.Describe(t.Context(), p, kp.ExchangeOptions{})
	if hErr != nil || sErr != nil || desc.TopologyMode != kp.TopologyManagedLocal {
		t.Fatalf("unexpected Describe: %+v h=%v s=%v", desc, hErr, sErr)
	}

	for _, badURL := range []string{
		"https://cloud.qdrant.io",
		"http://10.0.0.9:6333",
		"http://169.254.169.254",
		"http://localhost:6333",
	} {
		cfg, _ := json.Marshal(qdrantLocalConfig{EndpointURL: badURL})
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
		_, _ = io.WriteString(w, `{"status":{"error":"unauthorized `+testQdrantToken+`"}}`)
	}))
	defer authFailSrv.Close()
	cfg, _ := json.Marshal(qdrantLocalConfig{EndpointURL: authFailSrv.URL})
	tc, hErr, sErr := testkit.TestConnection(t.Context(), p, testkit.SampleTestConnectionRequest(cfg, secrets), kp.ExchangeOptions{SecretValues: secrets})
	if hErr != nil || sErr != nil || tc.OK || tc.ErrorCode != kp.CodeAuthFailed {
		t.Fatalf("expected CodeAuthFailed, got tc=%+v h=%v s=%v", tc, hErr, sErr)
	}
	if strings.Contains(tc.ErrorSummary, testQdrantToken) {
		t.Fatalf("runtimeToken leaked in errorSummary: %q", tc.ErrorSummary)
	}
}
