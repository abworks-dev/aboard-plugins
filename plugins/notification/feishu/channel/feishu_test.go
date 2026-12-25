package channel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidateFeishuConfig(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{
			name: "valid webhook mode",
			cfg:  Config{Mode: ModeWebhook, WebhookURL: "https://open.feishu.cn/open-apis/bot/v2/hook/abc"},
		},
		{
			name: "valid app mode",
			cfg:  Config{Mode: ModeApp, AppID: "cli_123", ReceiveIDType: "chat_id", ReceiveID: "oc_abc"},
		},
		{
			name:    "missing webhookUrl in webhook mode",
			cfg:     Config{Mode: ModeWebhook},
			wantErr: "webhookUrl",
		},
		{
			name:    "invalid receiveIdType in app mode",
			cfg:     Config{Mode: ModeApp, AppID: "cli_1", ReceiveIDType: "phone", ReceiveID: "123"},
			wantErr: "receiveIdType",
		},
		{
			name:    "ssrf blocked on webhookUrl",
			cfg:     Config{Mode: ModeWebhook, WebhookURL: "https://127.0.0.1/hook"},
			wantErr: "private",
		},
		{
			name:    "unsupported mode rejected",
			cfg:     Config{Mode: "bot"},
			wantErr: "unsupported mode",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(tc.cfg)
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

func TestFeishuWebhookInteractiveCardAndSignature(t *testing.T) {
	t.Parallel()

	fixedTime := time.Date(2026, 12, 25, 12, 30, 0, 0, time.UTC)
	secret := "feishu-bot-secret"
	var gotPayload map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "success"})
	}))
	defer srv.Close()

	c := &Client{Now: func() time.Time { return fixedTime }}
	r := c.Deliver(context.Background(), Config{
		Mode:                ModeWebhook,
		WebhookURL:          srv.URL,
		MsgFormat:           FormatInteractive,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	}, Secrets{SigningSecret: secret}, Message{
		OperationID:    "op-fs-1",
		Scope:          "workspace",
		WorkspaceName:  "法务工作区",
		Severity:       "critical",
		ActionRequired: true,
		Title:          "合同审批超时",
		Summary:        "请立即复核合同 #2026-09。",
		DeepLink:       "https://aboard.example.com/ws/legal/review/9",
		CreatedAt:      fixedTime.Format(time.RFC3339),
	})

	if r.Status != StatusDelivered {
		t.Fatalf("expected delivered, got %+v", r)
	}
	wantTS := strconv.FormatInt(fixedTime.Unix(), 10)
	wantSign := ComputeWebhookSign(secret, fixedTime.Unix())
	if gotPayload["timestamp"] != wantTS || gotPayload["sign"] != wantSign {
		t.Fatalf("signature mismatch: got ts=%v sign=%v, want ts=%s sign=%s", gotPayload["timestamp"], gotPayload["sign"], wantTS, wantSign)
	}
	if gotPayload["msg_type"] != "interactive" {
		t.Fatalf("expected interactive card, got %v", gotPayload["msg_type"])
	}
	card := gotPayload["card"].(map[string]any)
	header := card["header"].(map[string]any)
	if header["template"] != "red" {
		t.Fatalf("expected red critical card template, got %v", header["template"])
	}
}

func TestFeishuAppModeDeliveryAndErrors(t *testing.T) {
	t.Parallel()

	var authCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			authCalls.Add(1)
			var req map[string]string
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["app_id"] != "cli_test" || req["app_secret"] != "sec_test" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 10003, "msg": "invalid secret"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":                0,
				"tenant_access_token": "t-feishu-token-888",
				"expire":              7200,
			})
		case "/open-apis/im/v1/messages":
			if r.Header.Get("Authorization") != "Bearer t-feishu-token-888" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("receive_id_type") != "chat_id" {
				http.Error(w, "bad receive_id_type", http.StatusBadRequest)
				return
			}
			var req struct {
				ReceiveID string `json:"receive_id"`
				MsgType   string `json:"msg_type"`
				Content   string `json:"content"`
				UUID      string `json:"uuid"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.ReceiveID != "oc_group_1" || req.MsgType != "text" || req.UUID == "" {
				http.Error(w, "bad im request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"msg":  "success",
				"data": map[string]any{"message_id": "om_feishu_12345"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient()
	r := c.Deliver(context.Background(), Config{
		Mode:                ModeApp,
		AppID:               "cli_test",
		ReceiveIDType:       "chat_id",
		ReceiveID:           "oc_group_1",
		APIBaseURL:          srv.URL,
		MsgFormat:           FormatText,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	}, Secrets{AppSecret: "sec_test"}, Message{
		OperationID:    "op-app-1",
		IdempotencyKey: "idemp-app-1",
		Scope:          "console",
		Severity:       "info",
		Title:          "系统通知",
		Summary:        "插件更新已完成。",
	})
	if r.Status != StatusDelivered || r.RemoteMessageID != "om_feishu_12345" {
		t.Fatalf("expected delivered om_feishu_12345, got %+v", r)
	}
	if authCalls.Load() != 1 {
		t.Fatalf("expected 1 tenant_access_token call, got %d", authCalls.Load())
	}
}

func TestFeishuErrorAndUnknownSemantics(t *testing.T) {
	t.Parallel()

	t.Run("sign mismatch 19021 rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 19021, "msg": "sign match fail"})
		}))
		defer srv.Close()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			Mode: ModeWebhook, WebhookURL: srv.URL,
			AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{SigningSecret: "wrong"}, "console", "", "")
		if r.Status != StatusRejected || r.ErrorCode != "sign_mismatch" || r.Retryable {
			t.Fatalf("want rejected sign_mismatch, got %+v", r)
		}
	})

	t.Run("rate limit 11232 retryable failed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 11232, "msg": "frequency limited"})
		}))
		defer srv.Close()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			Mode: ModeWebhook, WebhookURL: srv.URL,
			AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{}, "console", "", "")
		if r.Status != StatusFailed || !r.Retryable || r.ErrorCode != "rate_limited" {
			t.Fatalf("want retryable failed rate_limited, got %+v", r)
		}
	})

	t.Run("5xx returns unknown (C-07)", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "internal error", http.StatusInternalServerError)
		}))
		defer srv.Close()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			Mode: ModeWebhook, WebhookURL: srv.URL,
			AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{}, "console", "", "")
		if r.Status != StatusUnknown || r.Retryable || r.ErrorCode != "upstream_500" {
			t.Fatalf("want unknown upstream_500, got %+v", r)
		}
	})

	t.Run("javascript deepLink stripped from interactive card", func(t *testing.T) {
		card := BuildInteractiveCard(Message{
			Title:    "XSS Check",
			Summary:  "body",
			DeepLink: "javascript:alert(1)",
		})
		elements := card["elements"].([]any)
		if len(elements) != 1 {
			t.Fatalf("expected unsafe javascript: deepLink button to be omitted, got %d elements", len(elements))
		}
	})
}
