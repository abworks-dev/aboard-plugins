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

const testBotToken = "123456789:ABCdefGHIjklMNOpqrsTUVwxyz0123456789"

func TestValidateTelegramConfigAndSecrets(t *testing.T) {
	t.Parallel()

	cfgCases := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{
			name: "valid numeric supergroup chatId with thread",
			cfg:  Config{ChatID: "-1001234567890", MessageThreadID: 42},
		},
		{
			name: "valid public channel username and custom https apiBaseUrl",
			cfg:  Config{ChatID: "@aboard_ops_alerts", APIBaseURL: "https://bot-api.example.com", ParseMode: ParseModePlain},
		},
		{
			name:    "missing chatId",
			cfg:     Config{},
			wantErr: "chatId",
		},
		{
			name:    "invalid chatId format",
			cfg:     Config{ChatID: "not a valid chat"},
			wantErr: "chatId",
		},
		{
			name:    "negative messageThreadId",
			cfg:     Config{ChatID: "123456", MessageThreadID: -1},
			wantErr: "messageThreadId",
		},
		{
			name:    "unsupported parseMode",
			cfg:     Config{ChatID: "123456", ParseMode: "MarkdownV2"},
			wantErr: "parseMode",
		},
		{
			name:    "non-https custom apiBaseUrl rejected",
			cfg:     Config{ChatID: "123456", APIBaseURL: "http://bot-api.example.com"},
			wantErr: "https",
		},
		{
			name:    "bot token embedded in apiBaseUrl rejected",
			cfg:     Config{ChatID: "123456", APIBaseURL: "https://api.telegram.org/bot" + testBotToken},
			wantErr: "botToken",
		},
		{
			name:    "ssrf private ip rejected",
			cfg:     Config{ChatID: "123456", APIBaseURL: "https://10.1.2.3:8443"},
			wantErr: "private",
		},
		{
			name:    "ssrf metadata ip rejected",
			cfg:     Config{ChatID: "123456", APIBaseURL: "https://169.254.169.254"},
			wantErr: "private",
		},
		{
			name:    "ssrf ipv6 loopback rejected",
			cfg:     Config{ChatID: "123456", APIBaseURL: "https://[::1]:8443"},
			wantErr: "private",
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

	if err := ValidateSecrets(Secrets{BotToken: testBotToken}, true); err != nil {
		t.Fatalf("expected valid botToken, got %v", err)
	}
	for _, bad := range []string{"", "short:token", "notdigits:ABCdefGHIjklMNOpqrsTUVwxyz012345", "123456789:../sendMessage?x=1"} {
		if err := ValidateSecrets(Secrets{BotToken: bad}, true); err == nil {
			t.Fatalf("expected invalid botToken %q to fail", bad)
		}
	}
}

func TestTelegramTLSDeliveryHTMLAndThread(t *testing.T) {
	t.Parallel()

	fixedTime := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)
	var gotPath string
	var gotPayload map[string]any

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"result": map[string]any{"message_id": 987654},
		})
	}))
	defer srv.Close()

	c := &Client{HTTPClient: srv.Client(), Now: func() time.Time { return fixedTime }}
	r := c.Deliver(context.Background(), Config{
		ChatID:                "-10099887766",
		MessageThreadID:       77,
		ParseMode:             ParseModeHTML,
		DisableWebPagePreview: true,
		APIBaseURL:            srv.URL,
		AllowPrivateNetwork:   true,
	}, Secrets{BotToken: testBotToken}, Message{
		OperationID:   "op-tg-1",
		Scope:         "workspace",
		WorkspaceName: "海外电商 <US>",
		Severity:      "warning",
		Title:         "退款率上升 & 审核",
		Summary:       "触发条件: rate > 5% <img src=x onerror=alert(1)>",
		DeepLink:      "https://aboard.example.com/ws/us/refunds?id=1&view=detail",
		CreatedAt:     fixedTime.Format(time.RFC3339),
	})

	if r.Status != StatusDelivered || r.RemoteMessageID != "987654" {
		t.Fatalf("expected delivered message_id 987654, got %+v", r)
	}
	if gotPath != "/bot"+testBotToken+"/sendMessage" {
		t.Fatalf("unexpected request path: %q", gotPath)
	}
	if gotPayload["chat_id"] != "-10099887766" || int64(gotPayload["message_thread_id"].(float64)) != 77 {
		t.Fatalf("unexpected chat_id/message_thread_id: %+v", gotPayload)
	}
	if gotPayload["parse_mode"] != "HTML" || gotPayload["disable_web_page_preview"] != true {
		t.Fatalf("unexpected parse_mode/preview flags: %+v", gotPayload)
	}
	text := gotPayload["text"].(string)
	if strings.Contains(text, "<img") || !strings.Contains(text, "&lt;img src=x onerror=alert(1)&gt;") {
		t.Fatalf("HTML summary was not escaped safely: %s", text)
	}
	if !strings.Contains(text, "海外电商 &lt;US&gt;") {
		t.Fatalf("workspaceName was not escaped safely: %s", text)
	}
	if !strings.Contains(text, `<a href="https://aboard.example.com/ws/us/refunds?id=1&amp;view=detail">在 Aboard 中查看</a>`) {
		t.Fatalf("deepLink anchor missing or unescaped: %s", text)
	}

	// Unsafe javascript: deepLink must be stripped.
	htmlNoXSS := BuildHTML(Message{Title: "t", Summary: "s", DeepLink: "javascript:alert(1)"})
	if strings.Contains(htmlNoXSS, "javascript:") {
		t.Fatalf("unsafe deepLink was not stripped: %s", htmlNoXSS)
	}
}

func TestTelegramTokenScrubbingAndSSRF(t *testing.T) {
	t.Parallel()

	t.Run("transport url.Error with full /bot<token>/sendMessage URL never leaks token", func(t *testing.T) {
		c := &Client{
			Now: time.Now,
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					return nil, &url.Error{
						Op:  "Post",
						URL: req.URL.String(),
						Err: errors.New("connection refused to " + req.URL.String()),
					}
				}),
			},
		}
		r := c.Deliver(context.Background(), Config{ChatID: "-100123456"}, Secrets{BotToken: testBotToken}, Message{
			Title:   "Alert",
			Summary: "Check token scrubbing",
		})
		if r.Status != StatusUnknown || r.Retryable {
			t.Fatalf("expected unknown non-retryable receipt, got %+v", r)
		}
		if strings.Contains(r.ErrorMessage, testBotToken) {
			t.Fatalf("botToken leaked in transport error: %s", r.ErrorMessage)
		}
	})

	t.Run("HTTP 401/429/502 scrub botToken even if upstream echoes it", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("X-Test-Case") {
			default:
				if strings.Contains(r.URL.Path, "sendMessage") {
					if r.URL.Path == "/401/bot"+testBotToken+"/sendMessage" {
						w.WriteHeader(http.StatusUnauthorized)
						_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized for bot` + testBotToken + `"}`))
						return
					}
					if r.URL.Path == "/429/bot"+testBotToken+"/sendMessage" {
						w.WriteHeader(http.StatusTooManyRequests)
						_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests"}`))
						return
					}
					w.WriteHeader(http.StatusBadGateway)
					_, _ = w.Write([]byte("bad gateway at /bot" + testBotToken + "/sendMessage"))
				}
			}
		}))
		defer srv.Close()

		c := &Client{HTTPClient: srv.Client(), Now: time.Now}
		msg := Message{Title: "t", Summary: "s"}

		r401 := c.Deliver(context.Background(), Config{ChatID: "123", APIBaseURL: srv.URL + "/401", AllowPrivateNetwork: true}, Secrets{BotToken: testBotToken}, msg)
		if r401.Status != StatusRejected || r401.ErrorCode != "unauthorized" || strings.Contains(r401.ErrorMessage, testBotToken) {
			t.Fatalf("unexpected 401 receipt or token leak: %+v", r401)
		}
		r429 := c.Deliver(context.Background(), Config{ChatID: "123", APIBaseURL: srv.URL + "/429", AllowPrivateNetwork: true}, Secrets{BotToken: testBotToken}, msg)
		if r429.Status != StatusFailed || !r429.Retryable || r429.ErrorCode != "rate_limited" {
			t.Fatalf("want retryable rate_limited, got %+v", r429)
		}
		r502 := c.Deliver(context.Background(), Config{ChatID: "123", APIBaseURL: srv.URL + "/502", AllowPrivateNetwork: true}, Secrets{BotToken: testBotToken}, msg)
		if r502.Status != StatusUnknown || r502.Retryable || strings.Contains(r502.ErrorMessage, testBotToken) {
			t.Fatalf("unexpected 502 receipt or token leak: %+v", r502)
		}
	})

	t.Run("dns rebinding to metadata ip blocked", func(t *testing.T) {
		c := &Client{
			Now: time.Now,
			ResolveIPs: func(_ context.Context, _ string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
			},
		}
		r := c.Deliver(context.Background(), Config{ChatID: "123", APIBaseURL: "https://selfhosted-tg.example.com"}, Secrets{BotToken: testBotToken}, Message{
			Title:   "t",
			Summary: "s",
		})
		if r.Status != StatusRejected || r.ErrorCode != "ssrf_blocked" {
			t.Fatalf("expected ssrf_blocked, got %+v", r)
		}
		if strings.Contains(r.ErrorMessage, testBotToken) {
			t.Fatalf("botToken leaked in ssrf error: %s", r.ErrorMessage)
		}
	})
}
