package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

func testDigest(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:])
}

func makeRerankRequest(query string, topK int, candidates []knowledge.PluginRerankCandidate) knowledge.PluginRequest {
	pkg := testDigest("pkg-rerank-gateway")
	cfg := testDigest("cfg-rerank-gateway")
	return knowledge.PluginRequest{
		Version:             knowledge.PluginProtocolVersion,
		Operation:           "rerank",
		Generation:          "gen-rerank-1",
		PackageDigest:       pkg,
		ConfigurationDigest: cfg,
		Rerank: &knowledge.PluginRerankRequest{
			WorkspaceID:   "ws-demo",
			PrincipalID:   "user-demo",
			Query:         query,
			TopK:          topK,
			PackageDigest: pkg,
			ConfigDigest:  cfg,
			Candidates:    candidates,
			Budget: knowledge.PluginBudget{
				MaxBytes:   1 << 20,
				MaxResults: 50,
				Timeout:    int64(5e9),
			},
		},
	}
}

func TestOfflineBM25AndPhraseRerankingDeterministic(t *testing.T) {
	cands := []knowledge.PluginRerankCandidate{
		{
			CandidateIndex: 0,
			Title:          "常规说明",
			Snippet:        "本段仅泛泛提及配置与部署流程。",
			InitialScore:   0.90,
		},
		{
			CandidateIndex: 1,
			Title:          "微内核安全边界",
			HeadingPath:    []string{"架构总览", "密钥零回显"},
			Snippet:        "插件必须遵守 Route-A 密钥零回显与 SSRF 防护策略，严禁泄露令牌。",
			InitialScore:   0.45,
		},
		{
			CandidateIndex: 2,
			Title:          "SSRF 概述",
			Snippet:        "介绍基本的网络隔离与代理转发原则。",
			InitialScore:   0.60,
		},
	}
	req := makeRerankRequest("Route-A 密钥零回显", 2, cands)
	res1, err := handleWithConfig(context.Background(), req, gatewayConfig{})
	if err != nil || res1.Status != "ok" || res1.Rerank == nil {
		t.Fatalf("offline rerank failed: err=%v status=%q msg=%q", err, res1.Status, res1.Error)
	}
	res2, err := handleWithConfig(context.Background(), req, gatewayConfig{})
	if err != nil || res2.Status != "ok" || res2.Rerank == nil {
		t.Fatalf("second offline rerank failed: err=%v status=%q msg=%q", err, res2.Status, res2.Error)
	}
	if len(res1.Rerank.Scores) != 2 {
		t.Fatalf("expected topK=2 scores, got %d", len(res1.Rerank.Scores))
	}
	if res1.Rerank.Scores[0].CandidateIndex != 1 {
		t.Fatalf("expected exact-phrase + heading candidate 1 ranked first, got %+v", res1.Rerank.Scores)
	}
	if res1.Rerank.Scores[0].Score != res2.Rerank.Scores[0].Score || res1.Rerank.Scores[0].CandidateIndex != res2.Rerank.Scores[0].CandidateIndex {
		t.Fatalf("offline rerank must be deterministic")
	}
}

func TestServePluginStdioFrameRoundTrip(t *testing.T) {
	req := makeRerankRequest("wiki outline", 2, []knowledge.PluginRerankCandidate{
		{CandidateIndex: 0, Snippet: "Unrelated weather forecast", InitialScore: 0.5},
		{CandidateIndex: 1, Title: "Wiki Outline", Snippet: "Structured wiki outline index", InitialScore: 0.4},
	})
	inFrame, err := knowledge.EncodePluginFrame(req)
	if err != nil {
		t.Fatalf("EncodePluginFrame: %v", err)
	}
	var out bytes.Buffer
	if err := knowledge.ServePlugin(context.Background(), bytes.NewReader(inFrame), &out, handle); err != nil {
		t.Fatalf("ServePlugin: %v", err)
	}
	var got knowledge.PluginResult
	if err := knowledge.DecodePluginFrame(out.Bytes(), &got); err != nil {
		t.Fatalf("DecodePluginFrame: %v", err)
	}
	if got.Status != "ok" || got.Rerank == nil || len(got.Rerank.Scores) != 2 || got.Rerank.Scores[0].CandidateIndex != 1 {
		t.Fatalf("unexpected stdio frame result: %+v", got)
	}
}

func TestExternalGatewaySuccessAndRouteASecretScrubbing(t *testing.T) {
	const testSecret = "sk-rerank-super-secret-99887766"

	t.Run("happy_path", func(t *testing.T) {
		var sawAuth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sawAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"index": 1, "relevance_score": 0.94},
					{"index": 0, "relevance_score": 0.21},
				},
			})
		}))
		defer srv.Close()

		req := makeRerankRequest("knowledge rerank", 2, []knowledge.PluginRerankCandidate{
			{CandidateIndex: 0, Snippet: "doc zero", InitialScore: 0.8},
			{CandidateIndex: 1, Snippet: "doc one", InitialScore: 0.3},
		})
		res, err := handleWithConfig(context.Background(), req, gatewayConfig{
			Endpoint:          srv.URL,
			APIKey:            testSecret,
			Model:             "bge-reranker-v2",
			AllowLoopbackHTTP: true,
		})
		if err != nil || res.Status != "ok" || res.Rerank == nil {
			t.Fatalf("external rerank failed: err=%v status=%q msg=%q", err, res.Status, res.Error)
		}
		if sawAuth != "Bearer "+testSecret {
			t.Fatalf("expected bearer header, got %q", sawAuth)
		}
		if len(res.Rerank.Scores) != 2 || res.Rerank.Scores[0].CandidateIndex != 1 || res.Rerank.Scores[0].Score != 0.94 {
			t.Fatalf("unexpected external scores: %+v", res.Rerank.Scores)
		}
		rawOut, _ := json.Marshal(res)
		if strings.Contains(string(rawOut), testSecret) {
			t.Fatalf("Route-A violation: secret leaked in success response")
		}
	})

	t.Run("route_a_401_echo_scrubbed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized caller token=" + r.Header.Get("Authorization")))
		}))
		defer srv.Close()

		req := makeRerankRequest("knowledge rerank", 1, []knowledge.PluginRerankCandidate{
			{CandidateIndex: 0, Snippet: "doc zero", InitialScore: 0.5},
		})
		res, err := handleWithConfig(context.Background(), req, gatewayConfig{
			Endpoint:          srv.URL,
			APIKey:            testSecret,
			AllowLoopbackHTTP: true,
		})
		if err != nil {
			t.Fatalf("expected structured error result, got protocol err: %v", err)
		}
		if res.Status != "error" || res.Error == "" {
			t.Fatalf("expected error status on 401, got %+v", res)
		}
		if strings.Contains(res.Error, testSecret) {
			t.Fatalf("Route-A violation: secret echoed in error=%q", res.Error)
		}
	})

	t.Run("reject_out_of_range_and_duplicate_remote_indices", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{"out_of_range", `{"results":[{"index":9,"relevance_score":0.9}]}`},
			{"duplicate", `{"results":[{"index":0,"relevance_score":0.9},{"index":0,"relevance_score":0.8}]}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()

				req := makeRerankRequest("q", 2, []knowledge.PluginRerankCandidate{
					{CandidateIndex: 0, Snippet: "a", InitialScore: 0.5},
					{CandidateIndex: 1, Snippet: "b", InitialScore: 0.4},
				})
				res, err := handleWithConfig(context.Background(), req, gatewayConfig{
					Endpoint:          srv.URL,
					AllowLoopbackHTTP: true,
				})
				if err != nil || res.Status != "error" {
					t.Fatalf("expected fail-closed error for %s, got err=%v status=%q", tc.name, err, res.Status)
				}
			})
		}
	})
}

func TestExternalGatewayBlocksSSRFAndDNSRebinding(t *testing.T) {
	req := makeRerankRequest("test", 1, []knowledge.PluginRerankCandidate{
		{CandidateIndex: 0, Snippet: "candidate", InitialScore: 0.5},
	})
	cases := []struct {
		name string
		cfg  gatewayConfig
	}{
		{"metadata_ip", gatewayConfig{Endpoint: "http://169.254.169.254/latest/meta-data", AllowLoopbackHTTP: true}},
		{"rfc1918_ip", gatewayConfig{Endpoint: "https://10.0.0.8/v1/rerank"}},
		{"plain_http_remote", gatewayConfig{Endpoint: "http://rerank.example.com/v1/rerank"}},
		{
			"dns_rebinding_to_private_ip",
			gatewayConfig{
				Endpoint: "https://rebind.example.com/v1/rerank",
				LookupNetIP: func(ctx context.Context, network, host string) ([]netip.Addr, error) {
					return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
				},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := handleWithConfig(context.Background(), req, tc.cfg)
			if err != nil || res.Status != "error" {
				t.Fatalf("expected SSRF block for %s, got err=%v status=%q", tc.name, err, res.Status)
			}
		})
	}
}

func TestRerankValidationRejectsInvalidInputs(t *testing.T) {
	cases := []struct {
		name string
		req  knowledge.PluginRequest
	}{
		{
			name: "duplicate_candidate_index",
			req: makeRerankRequest("q", 2, []knowledge.PluginRerankCandidate{
				{CandidateIndex: 0, Snippet: "a", InitialScore: 0.5},
				{CandidateIndex: 0, Snippet: "b", InitialScore: 0.4},
			}),
		},
		{
			name: "out_of_range_candidate_index",
			req: makeRerankRequest("q", 1, []knowledge.PluginRerankCandidate{
				{CandidateIndex: 5, Snippet: "a", InitialScore: 0.5},
			}),
		},
		{
			name: "nan_initial_score",
			req: makeRerankRequest("q", 1, []knowledge.PluginRerankCandidate{
				{CandidateIndex: 0, Snippet: "a", InitialScore: math.NaN()},
			}),
		},
		{
			name: "empty_query",
			req: makeRerankRequest("   ", 1, []knowledge.PluginRerankCandidate{
				{CandidateIndex: 0, Snippet: "a", InitialScore: 0.5},
			}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := handleWithConfig(context.Background(), tc.req, gatewayConfig{})
			if err != nil || res.Status != "error" {
				t.Fatalf("expected validation error for %s, got err=%v status=%q", tc.name, err, res.Status)
			}
		})
	}
}
