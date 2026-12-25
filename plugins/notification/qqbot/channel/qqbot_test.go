package channel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidateQQBotConfig(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{
			name: "valid group config",
			cfg:  Config{AppID: "102000001", TargetType: TargetGroup, GroupOpenID: "GRP_OPENID_123"},
		},
		{
			name: "valid c2c markdown config",
			cfg:  Config{AppID: "102000001", TargetType: TargetC2C, UserOpenID: "USR_OPENID_456", MsgFormat: MsgFormatMarkdown},
		},
		{
			name: "valid guild channel config",
			cfg:  Config{AppID: "102000001", TargetType: TargetChannel, ChannelID: "99887766"},
		},
		{
			name:    "missing appId",
			cfg:     Config{TargetType: TargetGroup, GroupOpenID: "GRP_1"},
			wantErr: "appId",
		},
		{
			name:    "path traversal in groupOpenId rejected",
			cfg:     Config{AppID: "102000001", TargetType: TargetGroup, GroupOpenID: "../evil"},
			wantErr: "groupOpenId",
		},
		{
			name:    "invalid targetType rejected",
			cfg:     Config{AppID: "102000001", TargetType: "dm"},
			wantErr: "unsupported targetType",
		},
		{
			name:    "private apiBaseUrl blocked by default",
			cfg:     Config{AppID: "102000001", TargetType: TargetGroup, GroupOpenID: "G1", APIBaseURL: "https://127.0.0.1"},
			wantErr: "private",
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

func TestQQBotAllTargetsAndTokenCache(t *testing.T) {
	t.Parallel()

	var authCalls atomic.Int32
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app/getAppAccessToken" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			AppID        string `json:"appId"`
			ClientSecret string `json:"clientSecret"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AppID != "102001" || req.ClientSecret != "sec-abc" {
			http.Error(w, "bad credentials", http.StatusUnauthorized)
			return
		}
		authCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "qq-access-tok-777",
			"expires_in":   "7200",
		})
	}))
	defer authSrv.Close()

	var gotPaths []string
	var gotBodies []map[string]any
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "QQBot qq-access-tok-777" {
			http.Error(w, "missing qqbot auth", http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotPaths = append(gotPaths, r.URL.Path)
		gotBodies = append(gotBodies, body)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "qq-msg-" + r.URL.Path})
	}))
	defer apiSrv.Close()

	client := NewClient()
	secrets := Secrets{ClientSecret: "sec-abc"}
	msg := Message{
		OperationID:    "op-qq-1",
		IdempotencyKey: "idemp-qq-1",
		Scope:          "workspace",
		WorkspaceName:  "运营工作区",
		Severity:       "warning",
		Title:          "库存预警",
		Summary:        "SKU-001 库存低于阈值。",
	}

	// 1. Group text message
	r1 := client.Deliver(context.Background(), Config{
		AppID: "102001", TargetType: TargetGroup, GroupOpenID: "GRP_A",
		MsgFormat: MsgFormatText, MsgID: "reply-1",
		AuthBaseURL: authSrv.URL, APIBaseURL: apiSrv.URL,
		AllowInsecureHTTP: true, AllowPrivateNetwork: true,
	}, secrets, msg)
	if r1.Status != StatusDelivered {
		t.Fatalf("group deliver failed: %+v", r1)
	}

	// 2. C2C markdown message (should reuse cached token!)
	r2 := client.Deliver(context.Background(), Config{
		AppID: "102001", TargetType: TargetC2C, UserOpenID: "USR_B",
		MsgFormat: MsgFormatMarkdown, EventID: "evt-2",
		AuthBaseURL: authSrv.URL, APIBaseURL: apiSrv.URL,
		AllowInsecureHTTP: true, AllowPrivateNetwork: true,
	}, secrets, msg)
	if r2.Status != StatusDelivered {
		t.Fatalf("c2c deliver failed: %+v", r2)
	}

	// 3. Guild channel message
	r3 := client.Deliver(context.Background(), Config{
		AppID: "102001", TargetType: TargetChannel, ChannelID: "CH_999",
		MsgFormat: MsgFormatText,
		AuthBaseURL: authSrv.URL, APIBaseURL: apiSrv.URL,
		AllowInsecureHTTP: true, AllowPrivateNetwork: true,
	}, secrets, msg)
	if r3.Status != StatusDelivered {
		t.Fatalf("channel deliver failed: %+v", r3)
	}

	if authCalls.Load() != 1 {
		t.Fatalf("expected OAuth token to be cached (1 call), got %d calls", authCalls.Load())
	}
	wantPaths := []string{
		"/v2/groups/GRP_A/messages",
		"/v2/users/USR_B/messages",
		"/channels/CH_999/messages",
	}
	for i, wp := range wantPaths {
		if gotPaths[i] != wp {
			t.Fatalf("path[%d] = %s, want %s", i, gotPaths[i], wp)
		}
	}
	if gotBodies[0]["msg_type"] != float64(0) || gotBodies[0]["msg_id"] != "reply-1" {
		t.Fatalf("unexpected group payload: %+v", gotBodies[0])
	}
	if gotBodies[1]["msg_type"] != float64(2) || gotBodies[1]["event_id"] != "evt-2" {
		t.Fatalf("unexpected c2c markdown payload: %+v", gotBodies[1])
	}
}

func TestQQBotErrorAndUnknownSemantics(t *testing.T) {
	t.Parallel()

	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-1", "expires_in": 7200})
	}))
	defer authSrv.Close()

	t.Run("quota exceeded 22009 maps to rejected quota_exceeded", func(t *testing.T) {
		apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 22009, "message": "active message limit exceeded"})
		}))
		defer apiSrv.Close()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			AppID: "100", TargetType: TargetGroup, GroupOpenID: "G1",
			AuthBaseURL: authSrv.URL, APIBaseURL: apiSrv.URL,
			AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{ClientSecret: "sec"}, "console", "", "")
		if r.Status != StatusRejected || r.Retryable || r.ErrorCode != "quota_exceeded" {
			t.Fatalf("want rejected quota_exceeded non-retryable, got %+v", r)
		}
	})

	t.Run("rate limit 304023 maps to retryable failed rate_limited", func(t *testing.T) {
		apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 304023, "message": "too many requests"})
		}))
		defer apiSrv.Close()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			AppID: "100", TargetType: TargetGroup, GroupOpenID: "G1",
			AuthBaseURL: authSrv.URL, APIBaseURL: apiSrv.URL,
			AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{ClientSecret: "sec"}, "console", "", "")
		if r.Status != StatusFailed || !r.Retryable || r.ErrorCode != "rate_limited" {
			t.Fatalf("want failed rate_limited retryable, got %+v", r)
		}
	})

	t.Run("5xx during delivery maps to unknown (C-07)", func(t *testing.T) {
		apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "gateway timeout", http.StatusGatewayTimeout)
		}))
		defer apiSrv.Close()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			AppID: "100", TargetType: TargetGroup, GroupOpenID: "G1",
			AuthBaseURL: authSrv.URL, APIBaseURL: apiSrv.URL,
			AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{ClientSecret: "sec"}, "console", "", "")
		if r.Status != StatusUnknown || r.Retryable || r.ErrorCode != "upstream_504" {
			t.Fatalf("want unknown upstream_504, got %+v", r)
		}
	})

	t.Run("timeout during delivery maps to unknown (C-07)", func(t *testing.T) {
		block := make(chan struct{})
		apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			<-block
			w.WriteHeader(http.StatusOK)
		}))
		defer func() {
			close(block)
			apiSrv.Close()
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		c := NewClient()
		r := c.TestSend(ctx, Config{
			AppID: "100", TargetType: TargetGroup, GroupOpenID: "G1",
			AuthBaseURL: authSrv.URL, APIBaseURL: apiSrv.URL,
			AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{ClientSecret: "sec"}, "console", "", "")
		if r.Status != StatusUnknown || r.Retryable || r.ErrorCode != "transport_timeout" {
			t.Fatalf("want unknown transport_timeout, got %+v", r)
		}
	})

	t.Run("pre-flight oauth 5xx maps to retryable failed (never sent)", func(t *testing.T) {
		badAuth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "oauth down", http.StatusServiceUnavailable)
		}))
		defer badAuth.Close()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			AppID: "100", TargetType: TargetGroup, GroupOpenID: "G1",
			AuthBaseURL: badAuth.URL, APIBaseURL: authSrv.URL,
			AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{ClientSecret: "sec"}, "console", "", "")
		if r.Status != StatusFailed || !r.Retryable {
			t.Fatalf("want retryable failed on pre-flight oauth 503, got %+v", r)
		}
	})
}
