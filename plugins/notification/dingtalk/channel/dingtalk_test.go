package channel

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestValidateDingTalkConfigAndSecrets(t *testing.T) {
	t.Parallel()

	cfgCases := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{
			name: "default official dingtalk endpoint",
			cfg:  Config{},
		},
		{
			name: "explicit official endpoint and text format",
			cfg:  Config{WebhookURL: DefaultWebhookURL, MsgFormat: FormatText, TimeoutSeconds: 20},
		},
		{
			name:    "reject non-https",
			cfg:     Config{WebhookURL: "http://oapi.dingtalk.com/robot/send"},
			wantErr: "https",
		},
		{
			name:    "reject untrusted host by default",
			cfg:     Config{WebhookURL: "https://evil.example.com/robot/send"},
			wantErr: "not allowed",
		},
		{
			name:    "reject access_token embedded in plain config url",
			cfg:     Config{WebhookURL: "https://oapi.dingtalk.com/robot/send?access_token=abcdef1234567890"},
			wantErr: "access_token",
		},
		{
			name:    "reject sign embedded in plain config url",
			cfg:     Config{WebhookURL: "https://oapi.dingtalk.com/robot/send?sign=abc"},
			wantErr: "sign",
		},
		{
			name:    "reject embedded userinfo",
			cfg:     Config{WebhookURL: "https://user:pass@oapi.dingtalk.com/robot/send"},
			wantErr: "credentials",
		},
		{
			name:    "reject loopback ip ssrf even with custom host",
			cfg:     Config{WebhookURL: "https://127.0.0.1/robot/send", AllowCustomHost: true},
			wantErr: "private",
		},
		{
			name:    "reject aws metadata ipv4 ssrf",
			cfg:     Config{WebhookURL: "https://169.254.169.254/latest/meta-data", AllowCustomHost: true},
			wantErr: "private",
		},
		{
			name:    "reject aws metadata ipv6 ssrf",
			cfg:     Config{WebhookURL: "https://[fd00:ec2::254]/latest/meta-data", AllowCustomHost: true},
			wantErr: "private",
		},
		{
			name:    "reject gcp metadata host ssrf",
			cfg:     Config{WebhookURL: "https://metadata.google.internal/computeMetadata/v1/", AllowCustomHost: true},
			wantErr: "private",
		},
		{
			name:    "reject rfc1918 private ip ssrf",
			cfg:     Config{WebhookURL: "https://10.0.0.8/robot/send", AllowCustomHost: true},
			wantErr: "private",
		},
		{
			name:    "reject cgnat ip ssrf",
			cfg:     Config{WebhookURL: "https://100.64.0.1/robot/send", AllowCustomHost: true},
			wantErr: "private",
		},
		{
			name:    "reject unsupported msgFormat",
			cfg:     Config{MsgFormat: "html"},
			wantErr: "msgFormat",
		},
		{
			name:    "reject invalid timeout",
			cfg:     Config{TimeoutSeconds: 99},
			wantErr: "timeoutSeconds",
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

	secretCases := []struct {
		name    string
		sec     Secrets
		wantErr string
	}{
		{
			name: "valid token and SEC signing secret",
			sec:  Secrets{AccessToken: "dt_token_0123456789abcdef", SigningSecret: "SEC0123456789abcdef0123456789"},
		},
		{
			name:    "missing accessToken",
			sec:     Secrets{},
			wantErr: "accessToken",
		},
		{
			name:    "weak short accessToken",
			sec:     Secrets{AccessToken: "short"},
			wantErr: "accessToken",
		},
		{
			name:    "accessToken with query injection",
			sec:     Secrets{AccessToken: "dt_token_0123456789&evil=1"},
			wantErr: "accessToken",
		},
		{
			name:    "signingSecret missing SEC prefix",
			sec:     Secrets{AccessToken: "dt_token_0123456789abcdef", SigningSecret: "plain_secret_without_prefix"},
			wantErr: "SEC",
		},
		{
			name:    "signingSecret too short",
			sec:     Secrets{AccessToken: "dt_token_0123456789abcdef", SigningSecret: "SEC123"},
			wantErr: "SEC",
		},
	}

	for _, tc := range secretCases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateSecrets(tc.sec, true)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestDingTalkTLSSigningAndMarkdownDelivery(t *testing.T) {
	t.Parallel()

	fixedTime := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	token := "dt_access_token_abcdef1234567890"
	signingSecret := "SECdingtalk_signing_secret_0123456789"

	var gotQuery url.Values
	var gotPayload map[string]any

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "errmsg": "ok"})
	}))
	defer srv.Close()

	c := &Client{
		HTTPClient: srv.Client(),
		Now:        func() time.Time { return fixedTime },
	}
	receipt := c.Deliver(context.Background(), Config{
		WebhookURL:          srv.URL + "/robot/send",
		MsgFormat:           FormatMarkdown,
		AllowCustomHost:     true,
		AllowPrivateNetwork: true,
	}, Secrets{
		AccessToken:   token,
		SigningSecret: signingSecret,
	}, Message{
		OperationID:    "op-dt-1",
		Scope:          "workspace",
		WorkspaceName:  "电商运营",
		Severity:       "critical",
		Title:          "订单同步延迟告警",
		Summary:        "最近 5 分钟内 12 笔订单同步失败。",
		DeepLink:       "https://aboard.example.com/ws/ecom/alerts/12",
		CreatedAt:      fixedTime.Format(time.RFC3339),
	})

	if receipt.Status != StatusDelivered {
		t.Fatalf("expected delivered, got %+v", receipt)
	}
	if gotQuery.Get("access_token") != token {
		t.Fatalf("unexpected access_token query param: %q", gotQuery.Get("access_token"))
	}

	// Independently verify DingTalk HMAC-SHA256(key=secret, msg="<tsMs>\n<secret>")
	wantTS := strconv.FormatInt(fixedTime.UnixMilli(), 10)
	if gotQuery.Get("timestamp") != wantTS {
		t.Fatalf("timestamp mismatch: got %q want %q", gotQuery.Get("timestamp"), wantTS)
	}
	mac := hmac.New(sha256.New, []byte(signingSecret))
	mac.Write([]byte(fmt.Sprintf("%s\n%s", wantTS, signingSecret)))
	wantSign := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if gotQuery.Get("sign") != wantSign {
		t.Fatalf("HMAC-SHA256 sign mismatch: got %q want %q", gotQuery.Get("sign"), wantSign)
	}

	if gotPayload["msgtype"] != "markdown" {
		t.Fatalf("expected markdown msgtype, got %v", gotPayload["msgtype"])
	}
	md := gotPayload["markdown"].(map[string]any)
	if !strings.Contains(md["title"].(string), "[严重] 订单同步延迟告警") {
		t.Fatalf("unexpected markdown title: %v", md["title"])
	}
	text := md["text"].(string)
	for _, want := range []string{"电商运营", "12 笔订单同步失败", "https://aboard.example.com/ws/ecom/alerts/12"} {
		if !strings.Contains(text, want) {
			t.Fatalf("markdown text missing %q: %s", want, text)
		}
	}
}

func TestDingTalkSSRFGuardAndSecretScrubbing(t *testing.T) {
	t.Parallel()

	token := "dt_super_secret_token_999888777"
	signingSecret := "SECsuper_secret_signing_key_999888"

	t.Run("dns rebinding to metadata ip blocked by safeDialContext", func(t *testing.T) {
		c := &Client{
			Now: time.Now,
			ResolveIPs: func(_ context.Context, _ string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
			},
		}
		r := c.Deliver(context.Background(), Config{
			WebhookURL: DefaultWebhookURL,
		}, Secrets{AccessToken: token, SigningSecret: signingSecret}, Message{
			Title:   "Alert",
			Summary: "Check SSRF",
		})
		if r.Status != StatusRejected || r.ErrorCode != "ssrf_blocked" || r.Retryable {
			t.Fatalf("expected ssrf_blocked rejection, got %+v", r)
		}
		if strings.Contains(r.ErrorMessage, token) || strings.Contains(r.ErrorMessage, signingSecret) {
			t.Fatalf("secret leaked in ssrf error: %s", r.ErrorMessage)
		}
	})

	t.Run("transport url.Error never leaks access_token or sign", func(t *testing.T) {
		c := &Client{
			Now: time.Now,
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					return nil, &url.Error{
						Op:  "Post",
						URL: req.URL.String(),
						Err: errors.New("dial tcp: connection reset by peer with " + token + " and " + signingSecret),
					}
				}),
			},
		}
		r := c.Deliver(context.Background(), Config{
			WebhookURL: DefaultWebhookURL,
		}, Secrets{AccessToken: token, SigningSecret: signingSecret}, Message{
			Title:   "Alert",
			Summary: "Transport failure",
		})
		if r.Status != StatusUnknown || r.Retryable {
			t.Fatalf("expected unknown non-retryable receipt, got %+v", r)
		}
		if strings.Contains(r.ErrorMessage, token) || strings.Contains(r.ErrorMessage, signingSecret) {
			t.Fatalf("secret leaked in transport error: %s", r.ErrorMessage)
		}
	})

	t.Run("error codes and javascript deepLink sanitization", func(t *testing.T) {
		_, mdText := BuildMarkdown(Message{
			Title:    "XSS",
			Summary:  "safe",
			DeepLink: "javascript:alert(1)",
		})
		if strings.Contains(mdText, "javascript:") {
			t.Fatalf("unsafe deepLink was not stripped: %s", mdText)
		}

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/sign-err":
				_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 310000, "errmsg": "sign not match"})
			case "/rate-limit":
				_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 130101, "errmsg": "send too fast"})
			case "/502-echo":
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte("failed for access_token=" + token + " secret=" + signingSecret))
			case "/redirect":
				http.Redirect(w, r, "https://127.0.0.1/internal", http.StatusFound)
			}
		}))
		defer srv.Close()

		c := &Client{HTTPClient: srv.Client(), Now: time.Now}
		baseCfg := func(path string) Config {
			return Config{WebhookURL: srv.URL + path, AllowCustomHost: true, AllowPrivateNetwork: true}
		}
		sec := Secrets{AccessToken: token, SigningSecret: signingSecret}
		msg := Message{Title: "t", Summary: "s"}

		if r := c.Deliver(context.Background(), baseCfg("/sign-err"), sec, msg); r.Status != StatusRejected || r.ErrorCode != "sign_mismatch" {
			t.Fatalf("want sign_mismatch rejected, got %+v", r)
		}
		if r := c.Deliver(context.Background(), baseCfg("/rate-limit"), sec, msg); r.Status != StatusFailed || !r.Retryable || r.ErrorCode != "rate_limited" {
			t.Fatalf("want retryable rate_limited, got %+v", r)
		}
		if r := c.Deliver(context.Background(), baseCfg("/redirect"), sec, msg); r.Status != StatusRejected || r.ErrorCode != "redirect_blocked" {
			t.Fatalf("want redirect_blocked, got %+v", r)
		}
		r502 := c.Deliver(context.Background(), baseCfg("/502-echo"), sec, msg)
		if r502.Status != StatusUnknown || r502.Retryable || r502.ErrorCode != "upstream_502" {
			t.Fatalf("want unknown upstream_502, got %+v", r502)
		}
		if strings.Contains(r502.ErrorMessage, token) || strings.Contains(r502.ErrorMessage, signingSecret) {
			t.Fatalf("secret leaked in HTTP 502 error message: %s", r502.ErrorMessage)
		}
	})
}
