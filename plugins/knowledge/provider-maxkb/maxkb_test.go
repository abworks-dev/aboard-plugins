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
	"testing"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider/testkit"
	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const testMaxKBKey = "application-maxkb-fixture-secret-4299"

func newMaxKBMockServer(t *testing.T, expectBearer bool) *httptest.Server {
	t.Helper()
	expectedAuth := testMaxKBKey
	if expectBearer {
		expectedAuth = "Bearer " + testMaxKBKey
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != expectedAuth {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":401,"message":"invalid credential `+testMaxKBKey+`"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/dataset":
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":[{"id":"ds-mkb-1","name":"Product Handbook","desc":"MaxKB clean-room test dataset","type":"0","embedding_mode_id":"bge-large-zh","document_count":1,"paragraph_count":2,"char_length":2048,"update_time":"2026-12-30T10:00:00Z"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/dataset/ds-mkb-1":
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"id":"ds-mkb-1","name":"Product Handbook","desc":"MaxKB clean-room test dataset","type":"0","embedding_mode_id":"bge-large-zh","document_count":1,"paragraph_count":2,"char_length":2048,"update_time":"2026-12-30T10:00:00Z","echo_secret":"`+testMaxKBKey+`"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/dataset/ds-mkb-1/document/1/20":
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"total":1,"records":[{"id":"doc-mkb-1","name":"onboarding.md","type":"0","char_length":1024,"paragraph_count":2,"status":"2","is_active":true,"version":"v1","content_hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","update_time":"2026-12-30T10:05:00Z"}]}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/dataset/ds-mkb-1/document/doc-mkb-1":
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"id":"doc-mkb-1","name":"onboarding.md","type":"0","char_length":1024,"paragraph_count":2,"status":"2","is_active":true,"hit_handling_method":"optimization","version":"v1","content_hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","update_time":"2026-12-30T10:05:00Z"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/dataset/ds-mkb-1/document/doc-mkb-1/paragraph/1/20":
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"total":1,"records":[{"id":"para-mkb-1","title":"Getting Started","content":"Connect Aboard to MaxKB via public HTTP API.","is_active":true,"version":"pv1"}]}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/dataset/ds-mkb-1/hit_test":
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":[{"id":"para-mkb-1","document_id":"doc-mkb-1","dataset_id":"ds-mkb-1","document_name":"onboarding.md","title":"Getting Started","content":"Connect Aboard to MaxKB via public HTTP API.","similarity":0.89,"comprehensive_score":0.92,"document_version":"v1","content_hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},{"id":"para-mkb-2","document_id":"doc-mkb-2","dataset_id":"ds-mkb-1","document_name":"faq.txt","title":"FAQ","content":"Unversioned external clue from MaxKB.","similarity":0.67}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":404,"message":"not found"}`)
		}
	}))
}

func TestMaxKBManifestUIAppAndComplianceSuite(t *testing.T) {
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

	srv := newMaxKBMockServer(t, false)
	defer srv.Close()

	validCfg, _ := json.Marshal(maxkbConfig{BaseURL: srv.URL, AllowLoopbackHTTP: true, DefaultDatasetID: "ds-mkb-1"})
	invalidCfg, _ := json.Marshal(maxkbConfig{BaseURL: "not-a-valid-url", AllowLoopbackHTTP: false})

	testkit.RunComplianceSuite(t, newMaxKBProvider(), testkit.ComplianceOptions{
		ValidConfig:   validCfg,
		InvalidConfig: invalidCfg,
		SecretKeys:    []string{"apiKey"},
		Secrets:       map[string]string{"apiKey": testMaxKBKey},
		DatasetRef:    "ds-mkb-1",
		DocumentID:    "doc-mkb-1",
		ChunkID:       "para-mkb-1",
		Query:         "public HTTP API",
		TopK:          5,
		ExchangeOptions: kp.ExchangeOptions{
			MaxFrameBytes: maxFrameBytes,
			SecretValues:  map[string]string{"apiKey": testMaxKBKey},
		},
	})
}

func TestMaxKBAll9ActionsCitationTrustAndBearerMode(t *testing.T) {
	srv := newMaxKBMockServer(t, true)
	defer srv.Close()

	p := newMaxKBProvider()
	cfg, _ := json.Marshal(maxkbConfig{
		BaseURL:           srv.URL + "/api",
		AllowLoopbackHTTP: true,
		AuthScheme:        "bearer",
		DefaultDatasetID:  "ds-mkb-1",
	})
	secrets := map[string]string{"apiKey": testMaxKBKey}
	opts := kp.ExchangeOptions{MaxFrameBytes: maxFrameBytes, SecretValues: secrets}

	// 1. Describe is offline and declares all 7 capabilities.
	desc, hErr, sErr := testkit.Describe(t.Context(), p, opts)
	if hErr != nil || sErr != nil || desc.ProviderType != "maxkb" || !desc.HasCapability(kp.CapabilityListChunks) {
		t.Fatalf("unexpected Describe result: desc=%+v h=%v s=%v", desc, hErr, sErr)
	}

	// 2. TestConnection succeeds with /api prefix and bearer mode.
	tc, hErr, sErr := testkit.TestConnection(t.Context(), p, testkit.SampleTestConnectionRequest(cfg, secrets), opts)
	if hErr != nil || sErr != nil || !tc.OK {
		t.Fatalf("TestConnection failed: tc=%+v h=%v s=%v", tc, hErr, sErr)
	}

	// 3. ListDatasets / GetDataset / ListDocuments / GetDocument / ListChunks
	dsList, hErr, sErr := testkit.ListDatasets(t.Context(), p, testkit.SampleListDatasetsRequest(cfg, secrets), opts)
	if hErr != nil || sErr != nil || len(dsList.Datasets) != 1 || dsList.Datasets[0].DatasetRef != "ds-mkb-1" {
		t.Fatalf("ListDatasets failed: res=%+v h=%v s=%v", dsList, hErr, sErr)
	}
	dsDetail, hErr, sErr := testkit.GetDataset(t.Context(), p, testkit.SampleGetDatasetRequest(cfg, secrets, "ds-mkb-1"), opts)
	if hErr != nil || sErr != nil || dsDetail.Name != "Product Handbook" {
		t.Fatalf("GetDataset failed: res=%+v h=%v s=%v", dsDetail, hErr, sErr)
	}
	docList, hErr, sErr := testkit.ListDocuments(t.Context(), p, testkit.SampleListDocumentsRequest(cfg, secrets, "ds-mkb-1"), opts)
	if hErr != nil || sErr != nil || len(docList.Documents) != 1 || docList.Documents[0].ParseStatus != kp.ParseStatusReady {
		t.Fatalf("ListDocuments failed: res=%+v h=%v s=%v", docList, hErr, sErr)
	}
	docDetail, hErr, sErr := testkit.GetDocument(t.Context(), p, testkit.SampleGetDocumentRequest(cfg, secrets, "ds-mkb-1", "doc-mkb-1"), opts)
	if hErr != nil || sErr != nil || docDetail.Title != "onboarding.md" {
		t.Fatalf("GetDocument failed: res=%+v h=%v s=%v", docDetail, hErr, sErr)
	}
	chunks, hErr, sErr := testkit.ListChunks(t.Context(), p, testkit.SampleListChunksRequest(cfg, secrets, "ds-mkb-1", "doc-mkb-1"), opts)
	if hErr != nil || sErr != nil || len(chunks.Chunks) != 1 || chunks.Chunks[0].Location == nil || chunks.Chunks[0].Location.Kind != kp.LocationExternalChunk || chunks.Chunks[0].Metadata["paragraphTitle"] != "Getting Started" {
		t.Fatalf("ListChunks failed: res=%+v h=%v s=%v", chunks, hErr, sErr)
	}

	// 4. Retrieve clamps CitationTrust (never host_verified) and honors searchMode params.
	retReq := testkit.SampleRetrieveRequest(cfg, secrets, "ds-mkb-1", "public HTTP API", 5)
	retReq.Params = json.RawMessage(`{"searchMode":"blend","similarity":0.2}`)
	retRes, hErr, sErr := testkit.Retrieve(t.Context(), p, retReq, opts)
	if hErr != nil || sErr != nil || len(retRes.Hits) != 2 {
		t.Fatalf("Retrieve failed: res=%+v h=%v s=%v", retRes, hErr, sErr)
	}
	if retRes.Hits[0].CitationTrust != kp.CitationTrustSnapshotVerifiable || retRes.Hits[0].Score != 0.92 {
		t.Fatalf("unexpected hit 0: %+v", retRes.Hits[0])
	}
	if retRes.Hits[1].CitationTrust != kp.CitationTrustUnverifiedClue {
		t.Fatalf("expected unversioned hit 1 to stay unverified_clue, got %s", retRes.Hits[1].CitationTrust)
	}
	for _, hit := range retRes.Hits {
		if hit.CitationTrust == kp.CitationTrustHostVerified {
			t.Fatalf("external MaxKB hit illegally self-escalated to host_verified")
		}
	}
}

func TestMaxKBSSRFAndSecretEchoGuard(t *testing.T) {
	p := newMaxKBProvider()
	secrets := map[string]string{"apiKey": testMaxKBKey}

	blocked := []struct {
		url      string
		loopback bool
	}{
		{"http://127.0.0.1:8080", false},
		{"https://[::1]:8080", false},
		{"http://169.254.169.254/latest/meta-data", true},
		{"https://10.0.0.5/api", true},
		{"https://192.168.1.10/api", true},
		{"https://[fd00::1]/api", true},
		{"https://[64:ff9b::10.0.0.1]/api", true},
		{"https://service.internal/api", true},
		{"http://public.example.org/api", true},
	}
	for _, tc := range blocked {
		cfg, _ := json.Marshal(maxkbConfig{BaseURL: tc.url, AllowLoopbackHTTP: tc.loopback})
		res, hErr, sErr := testkit.ValidateConnection(t.Context(), p, testkit.SampleValidateConnectionRequest(cfg, []string{"apiKey"}, secrets), kp.ExchangeOptions{})
		if hErr != nil || sErr != nil || res.Valid {
			t.Errorf("ValidateConnection accepted disallowed endpoint %s (loopback=%v): res=%+v h=%v s=%v", tc.url, tc.loopback, res, hErr, sErr)
		}
	}

	// DNS rebinding to cloud metadata IP must fail closed with SSRF_BLOCKED.
	rebind := newMaxKBProvider()
	rebind.lookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
	}
	rebindCfg, _ := json.Marshal(maxkbConfig{BaseURL: "https://maxkb.example.com", AllowLoopbackHTTP: false})
	_, hErr, _ := testkit.TestConnection(t.Context(), rebind, testkit.SampleTestConnectionRequest(rebindCfg, secrets), kp.ExchangeOptions{})
	var pe *kp.ProviderError
	if !errors.As(hErr, &pe) || pe.Code != kp.CodeSSRFBlocked {
		t.Fatalf("expected SSRF_BLOCKED on DNS rebind, got hErr=%+v", hErr)
	}

	// Unauthorized upstream echoing the secret must redact apiKey completely (Route-A guard).
	srv := newMaxKBMockServer(t, true) // expects Bearer, while client sends raw -> 401 echoing testMaxKBKey
	defer srv.Close()
	cfg, _ := json.Marshal(maxkbConfig{BaseURL: srv.URL, AllowLoopbackHTTP: true})
	tc, hErr, sErr := testkit.TestConnection(t.Context(), p, testkit.SampleTestConnectionRequest(cfg, secrets), kp.ExchangeOptions{SecretValues: secrets})
	if hErr != nil || sErr != nil || tc.OK || tc.ErrorCode != kp.CodeAuthFailed {
		t.Fatalf("expected CodeAuthFailed on 401, got tc=%+v h=%v s=%v", tc, hErr, sErr)
	}
	if strings.Contains(tc.ErrorSummary, testMaxKBKey) {
		t.Fatalf("Route-A secret leak in TestConnection errorSummary: %q", tc.ErrorSummary)
	}
}
