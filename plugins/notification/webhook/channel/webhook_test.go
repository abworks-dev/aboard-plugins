package channel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestValidateConfig(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{
			name: "valid https webhook",
			cfg: Config{
				URL:            "https://hooks.example.com/notify",
				Method:         "POST",
				Headers:        map[string]string{"X-Tenant": "acme"},
				TimeoutSeconds: 15,
			},
		},
		{
			name:    "empty url rejected",
			cfg:     Config{},
			wantErr: "url is required",
		},
		{
			name:    "insecure http blocked by default",
			cfg:     Config{URL: "http://hooks.example.com/notify"},
			wantErr: "https scheme",
		},
		{
			name:    "userinfo in url rejected",
			cfg:     Config{URL: "https://user:secret@hooks.example.com/notify"},
			wantErr: "embed credentials",
		},
		{
			name:    "ssrf loopback blocked by default",
			cfg:     Config{URL: "https://127.0.0.1/hook"},
			wantErr: "private, loopback, or link-local",
		},
		{
			name:    "ssrf cloud metadata blocked by default",
			cfg:     Config{URL: "https://169.254.169.254/latest/meta-data/"},
			wantErr: "private, loopback, or link-local",
		},
		{
			name:    "ssrf localhost blocked by default",
			cfg:     Config{URL: "https://localhost:8443/hook"},
			wantErr: "private, loopback, or link-local",
		},
		{
			name:    "unsupported method rejected",
			cfg:     Config{URL: "https://hooks.example.com/notify", Method: "DELETE"},
			wantErr: "unsupported webhook method",
		},
		{
			name:    "timeout above max rejected",
			cfg:     Config{URL: "https://hooks.example.com/notify", TimeoutSeconds: 120},
			wantErr: "timeoutSeconds",
		},
		{
			name: "header injection crlf rejected",
			cfg: Config{
				URL:     "https://hooks.example.com/notify",
				Headers: map[string]string{"X-Test": "ok\r\nX-Evil: injected"},
			},
			wantErr: "forbidden control or CRLF",
		},
		{
			name: "reserved host header rejected",
			cfg: Config{
				URL:     "https://hooks.example.com/notify",
				Headers: map[string]string{"Host": "evil.example.com"},
			},
			wantErr: "reserved",
		},
		{
			name: "trusted local testing allowed when opted in",
			cfg: Config{
				URL:                 "http://127.0.0.1:8080/hook",
				AllowInsecureHTTP:   true,
				AllowPrivateNetwork: true,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(tc.cfg)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected valid config, got error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestDeliverSuccessWithHMACSignatureAndHeaders(t *testing.T) {
	t.Parallel()

	fixedTime := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	secret := "whsec_test_secret_123"
	var gotMethod, gotSig, gotTS, gotIdemp, gotAuth, gotCustom string
	var gotBody []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotSig = r.Header.Get("X-Aboard-Signature-256")
		gotTS = r.Header.Get("X-Aboard-Timestamp")
		gotIdemp = r.Header.Get("Idempotency-Key")
		gotAuth = r.Header.Get("Authorization")
		gotCustom = r.Header.Get("X-Env")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"messageId":"wh-msg-42"}`))
	}))
	defer srv.Close()

	client := &Client{
		Now: func() time.Time { return fixedTime },
	}
	cfg := Config{
		URL:                 srv.URL,
		Method:              "PUT",
		Headers:             map[string]string{"X-Env": "staging"},
		TimeoutSeconds:      5,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	}
	msg := Message{
		OperationID:    "op-100",
		IdempotencyKey: "idemp-100",
		NotificationID: "notif-100",
		Scope:          "workspace",
		WorkspaceID:    "ws-abc",
		WorkspaceName:  "财务工作区",
		Category:       "action_required",
		Severity:       "warning",
		ActionRequired: true,
		Title:          "待审批任务",
		Summary:        "请确认付款申请 #42。",
		DeepLink:       "aboard://workspace/ws-abc/tasks/42",
		CreatedAt:      fixedTime.Format(time.RFC3339),
		RedactionLevel: "minimal",
	}

	receipt := client.Deliver(context.Background(), cfg, Secrets{
		SigningSecret: secret,
		BearerToken:   "tok-xyz",
	}, msg)

	if receipt.Status != StatusDelivered || receipt.RemoteMessageID != "wh-msg-42" || receipt.Retryable {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	if gotMethod != http.MethodPut || gotIdemp != "idemp-100" || gotAuth != "Bearer tok-xyz" || gotCustom != "staging" {
		t.Fatalf("unexpected headers: method=%s idemp=%s auth=%s custom=%s", gotMethod, gotIdemp, gotAuth, gotCustom)
	}
	expectedSig := ComputeSignature(secret, gotTS, gotBody)
	if gotSig != expectedSig {
		t.Fatalf("signature mismatch: got %s, want %s", gotSig, expectedSig)
	}
	var payload map[string]any
	if err := json.Unmarshal(gotBody, &payload); err != nil {
		t.Fatalf("invalid JSON body: %v", err)
	}
	if payload["event"] != "aboard.notification" || payload["title"] != "待审批任务" {
		t.Fatalf("unexpected payload: %+v", payload)
	}
}

func TestDeliverStatusSemantics(t *testing.T) {
	t.Parallel()

	t.Run("4xx rejected non-retryable", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
		}))
		defer srv.Close()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			URL: srv.URL, AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{}, "console", "", "")
		if r.Status != StatusRejected || r.Retryable || r.ErrorCode != "http_401" {
			t.Fatalf("want rejected non-retryable http_401, got %+v", r)
		}
	})

	t.Run("429 rejected non-retryable rate_limited", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "slow down", http.StatusTooManyRequests)
		}))
		defer srv.Close()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			URL: srv.URL, AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{}, "console", "", "")
		if r.Status != StatusRejected || r.Retryable || r.ErrorCode != "rate_limited" {
			t.Fatalf("want rejected non-retryable rate_limited, got %+v", r)
		}
	})

	t.Run("5xx returns unknown non-retryable (C-07)", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "bad gateway", http.StatusBadGateway)
		}))
		defer srv.Close()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			URL: srv.URL, AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{}, "console", "", "")
		if r.Status != StatusUnknown || r.Retryable || r.ErrorCode != "upstream_502" {
			t.Fatalf("want unknown non-retryable upstream_502, got %+v", r)
		}
	})

	t.Run("timeout returns unknown (C-07)", func(t *testing.T) {
		block := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			<-block
			w.WriteHeader(http.StatusOK)
		}))
		defer func() {
			close(block)
			srv.Close()
		}()

		c := NewClient()
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancel()
		r := c.TestSend(ctx, Config{
			URL: srv.URL, TimeoutSeconds: 5, AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{}, "console", "", "")
		if r.Status != StatusUnknown || r.Retryable || r.ErrorCode != "transport_timeout" {
			t.Fatalf("want unknown transport_timeout, got %+v", r)
		}
	})

	t.Run("unexpected EOF returns unknown (C-07)", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				return
			}
			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}))
		defer srv.Close()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			URL: srv.URL, AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{}, "console", "", "")
		if r.Status != StatusUnknown || r.Retryable {
			t.Fatalf("want unknown on EOF hijack close, got %+v", r)
		}
	})

	t.Run("redirect blocked", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://169.254.169.254/latest", http.StatusFound)
		}))
		defer srv.Close()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			URL: srv.URL, AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{}, "console", "", "")
		if r.Status != StatusRejected || r.ErrorCode != "redirect_blocked" {
			t.Fatalf("want redirect_blocked, got %+v", r)
		}
	})
}
