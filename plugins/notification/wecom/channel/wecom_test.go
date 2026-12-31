package channel

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestValidateWeComConfigAndSecrets(t *testing.T) {
	t.Parallel()

	cfgCases := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{
			name: "default official wecom endpoint",
			cfg:  Config{},
		},
		{
			name:    "reject non-https",
			cfg:     Config{WebhookURL: "http://qyapi.weixin.qq.com/cgi-bin/webhook/send"},
			wantErr: "https",
		},
		{
			name:    "reject untrusted host by default",
			cfg:     Config{WebhookURL: "https://evil.example.com/cgi-bin/webhook/send"},
			wantErr: "not allowed",
		},
		{
			name:    "reject key query param in plain config url",
			cfg:     Config{WebhookURL: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=693a91f6-7xxx-4bc4-97a0"},
			wantErr: "key",
		},
		{
			name:    "reject metadata ip ssrf",
			cfg:     Config{WebhookURL: "https://169.254.169.254/latest/meta-data", AllowCustomHost: true},
			wantErr: "private",
		},
		{
			name:    "reject private ip ssrf",
			cfg:     Config{WebhookURL: "https://192.168.1.10/webhook", AllowCustomHost: true},
			wantErr: "private",
		},
		{
			name:    "reject localhost ssrf",
			cfg:     Config{WebhookURL: "https://localhost/webhook", AllowCustomHost: true},
			wantErr: "private",
		},
		{
			name:    "reject unsupported format",
			cfg:     Config{MsgFormat: "card"},
			wantErr: "msgFormat",
		},
	}

	for _, tc := range cfgCases {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(tc.cfg)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantErr)) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	if err := ValidateSecrets(Secrets{WebhookKey: "693a91f6-7aaa-4bc4-97a0-0ec2sifa5aaa"}, true); err != nil {
		t.Fatalf("expected valid webhookKey, got %v", err)
	}
	for _, bad := range []string{"", "too-short", "693a91f6-7aaa-4bc4&evil=1", "693a91f6 7aaa 4bc4 97a0"} {
		if err := ValidateSecrets(Secrets{WebhookKey: bad}, true); err == nil {
			t.Fatalf("expected invalid webhookKey %q to fail", bad)
		}
	}
}

func TestWeComTLSMarkdownAndSanitization(t *testing.T) {
	t.Parallel()

	fixedTime := time.Date(2026, 12, 29, 10, 30, 0, 0, time.UTC)
	key := "693a91f6-7aaa-4bc4-97a0-0ec2sifa5aaa"
	var gotKey string
	var gotPayload map[string]any

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.URL.Query().Get("key")
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "errmsg": "ok"})
	}))
	defer srv.Close()

	c := &Client{HTTPClient: srv.Client(), Now: func() time.Time { return fixedTime }}
	r := c.Deliver(context.Background(), Config{
		WebhookURL:          srv.URL + "/cgi-bin/webhook/send",
		MsgFormat:           FormatMarkdown,
		AllowCustomHost:     true,
		AllowPrivateNetwork: true,
	}, Secrets{WebhookKey: key}, Message{
		OperationID:   "op-wc-1",
		Scope:         "workspace",
		WorkspaceName: "供应链运营",
		Severity:      "critical",
		Title:         "仓库库存预警",
		Summary:       "SKU <script>alert(1)</script> 库存不足 10 件。",
		DeepLink:      "https://aboard.example.com/ws/scm/sku/1",
		CreatedAt:     fixedTime.Format(time.RFC3339),
	})

	if r.Status != StatusDelivered {
		t.Fatalf("expected delivered, got %+v", r)
	}
	if gotKey != key {
		t.Fatalf("key query mismatch: got %q want %q", gotKey, key)
	}
	if gotPayload["msgtype"] != "markdown" {
		t.Fatalf("expected markdown msgtype, got %v", gotPayload["msgtype"])
	}
	content := gotPayload["markdown"].(map[string]any)["content"].(string)
	if !strings.Contains(content, `<font color="warning">[严重]</font>`) {
		t.Fatalf("missing severity badge in markdown: %s", content)
	}
	if strings.Contains(content, "<script>") || !strings.Contains(content, "&lt;script&gt;") {
		t.Fatalf("raw angle brackets in summary were not escaped: %s", content)
	}
	if !strings.Contains(content, "https://aboard.example.com/ws/scm/sku/1") {
		t.Fatalf("missing deepLink in markdown: %s", content)
	}

	// Unsafe javascript: deepLink must be stripped.
	mdNoXSS := BuildMarkdown(Message{Title: "t", Summary: "s", DeepLink: "javascript:alert(1)"})
	if strings.Contains(mdNoXSS, "javascript:") {
		t.Fatalf("unsafe deepLink was not stripped: %s", mdNoXSS)
	}
}

func TestWeComSSRFAndSecretScrubbing(t *testing.T) {
	t.Parallel()

	key := "wecom_secret_key_9988776655443322"

	t.Run("dns resolving to loopback blocked", func(t *testing.T) {
		c := &Client{
			Now: time.Now,
			ResolveIPs: func(_ context.Context, _ string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
			},
		}
		r := c.Deliver(context.Background(), Config{}, Secrets{WebhookKey: key}, Message{Title: "t", Summary: "s"})
		if r.Status != StatusRejected || r.ErrorCode != "ssrf_blocked" {
			t.Fatalf("expected ssrf_blocked, got %+v", r)
		}
		if strings.Contains(r.ErrorMessage, key) {
			t.Fatalf("webhookKey leaked in ssrf error: %s", r.ErrorMessage)
		}
	})

	t.Run("transport url.Error and HTTP 502 scrub webhookKey", func(t *testing.T) {
		c := &Client{
			Now: time.Now,
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					return nil, &url.Error{
						Op:  "Post",
						URL: req.URL.String(),
						Err: errors.New("tls handshake failed for key=" + key),
					}
				}),
			},
		}
		r := c.Deliver(context.Background(), Config{}, Secrets{WebhookKey: key}, Message{Title: "t", Summary: "s"})
		if r.Status != StatusUnknown || r.Retryable {
			t.Fatalf("expected unknown non-retryable receipt, got %+v", r)
		}
		if strings.Contains(r.ErrorMessage, key) {
			t.Fatalf("webhookKey leaked in transport error: %s", r.ErrorMessage)
		}

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/rate":
				_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 45009, "errmsg": "reach max api daily quota limit"})
			case "/badkey":
				_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 93000, "errmsg": "invalid webhook url key=" + key})
			case "/502":
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte("upstream failed with " + key))
			}
		}))
		defer srv.Close()

		c2 := &Client{HTTPClient: srv.Client(), Now: time.Now}
		cfg := func(p string) Config {
			return Config{WebhookURL: srv.URL + p, AllowCustomHost: true, AllowPrivateNetwork: true}
		}
		if r := c2.Deliver(context.Background(), cfg("/rate"), Secrets{WebhookKey: key}, Message{Title: "t", Summary: "s"}); r.Status != StatusFailed || !r.Retryable || r.ErrorCode != "rate_limited" {
			t.Fatalf("want retryable rate_limited, got %+v", r)
		}
		rBad := c2.Deliver(context.Background(), cfg("/badkey"), Secrets{WebhookKey: key}, Message{Title: "t", Summary: "s"})
		if rBad.Status != StatusRejected || rBad.ErrorCode != "invalid_webhook_key" || strings.Contains(rBad.ErrorMessage, key) {
			t.Fatalf("unexpected badkey receipt or secret leak: %+v", rBad)
		}
		r502 := c2.Deliver(context.Background(), cfg("/502"), Secrets{WebhookKey: key}, Message{Title: "t", Summary: "s"})
		if r502.Status != StatusUnknown || r502.Retryable || strings.Contains(r502.ErrorMessage, key) {
			t.Fatalf("unexpected 502 receipt or secret leak: %+v", r502)
		}
	})
}
