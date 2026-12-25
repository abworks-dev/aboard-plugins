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
	"unicode/utf8"
)

func TestValidateClawBotConfig(t *testing.T) {
	t.Parallel()

	if err := Validate(Config{
		IlinkBotID:   "bot-123@im.bot",
		TargetUserID: "user-456@im.wechat",
	}); err != nil {
		t.Fatalf("expected valid default config, got %v", err)
	}

	if err := Validate(Config{AllowPendingBind: true}); err != nil {
		t.Fatalf("expected allowPendingBind to validate without bot/user ids, got %v", err)
	}

	if err := Validate(Config{IlinkBotID: "bot-1"}); err == nil || !strings.Contains(err.Error(), "targetUserId") {
		t.Fatalf("expected missing targetUserId error, got %v", err)
	}

	if err := Validate(Config{
		BaseURL:      "http://ilinkai.weixin.qq.com",
		IlinkBotID:   "bot-1",
		TargetUserID: "user-1",
	}); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("expected https scheme error, got %v", err)
	}

	if err := Validate(Config{
		BaseURL:      "https://127.0.0.1:8443",
		IlinkBotID:   "bot-1",
		TargetUserID: "user-1",
	}); err == nil || !strings.Contains(err.Error(), "private") {
		t.Fatalf("expected SSRF error, got %v", err)
	}

	if err := Validate(Config{
		IlinkBotID:    "bot-1",
		TargetUserID:  "user-1",
		MaxChunkRunes: 9999,
	}); err == nil || !strings.Contains(err.Error(), "maxChunkRunes") {
		t.Fatalf("expected maxChunkRunes bounds error, got %v", err)
	}
}

func TestQRCodeLoginFlow(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ilink/bot/get_bot_qrcode":
			if r.URL.Query().Get("bot_type") != "3" {
				http.Error(w, "bad bot_type", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":                0,
				"qrcode":             "qr-token-abc",
				"qrcode_img_content": "https://ilinkai.weixin.qq.com/qr/abc",
				"expires_in":         300,
			})
		case "/ilink/bot/get_qrcode_status":
			if r.URL.Query().Get("qrcode") != "qr-token-abc" {
				http.Error(w, "unknown qrcode", http.StatusBadRequest)
				return
			}
			if r.Header.Get("iLink-App-ClientVersion") != "1" {
				http.Error(w, "missing client version header", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":           0,
				"status":        "confirmed",
				"bot_token":     "ilink_secret_tok_999",
				"ilink_bot_id":  "clawbot-001@im.bot",
				"baseurl":       "https://ilinkai.weixin.qq.com",
				"ilink_user_id": "owner-001@im.wechat",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient()
	cfg := Config{
		BaseURL:             srv.URL,
		AllowPendingBind:    true,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	}

	qr, err := client.GetBotQRCode(context.Background(), cfg)
	if err != nil {
		t.Fatalf("GetBotQRCode failed: %v", err)
	}
	if qr.QRCode != "qr-token-abc" || qr.ExpiresInSeconds != 300 {
		t.Fatalf("unexpected qr result: %+v", qr)
	}

	st, err := client.GetQRCodeStatus(context.Background(), cfg, qr.QRCode)
	if err != nil {
		t.Fatalf("GetQRCodeStatus failed: %v", err)
	}
	if st.Status != "confirmed" || st.BotToken != "ilink_secret_tok_999" || st.IlinkBotID != "clawbot-001@im.bot" {
		t.Fatalf("unexpected qr status: %+v", st)
	}
}

func TestSplitTextUTF8SafeChunkingAndTruncation(t *testing.T) {
	t.Parallel()

	longCJK := strings.Repeat("甲乙丙丁戊己庚辛壬癸\n", 500) // 5500 runes
	chunks := SplitText(longCJK, 4000, SplitModeChunk, 5)
	if len(chunks) != 2 {
		t.Fatalf("expected 2 chunks for 5500 runes, got %d", len(chunks))
	}
	for i, ch := range chunks {
		if !utf8.ValidString(ch) {
			t.Fatalf("chunk %d invalid UTF-8", i)
		}
		if rc := utf8.RuneCountInString(ch); rc > 4000 {
			t.Fatalf("chunk %d exceeded 4000 runes: %d", i, rc)
		}
	}
	if !strings.HasPrefix(chunks[0], "[1/2]\n") || !strings.HasPrefix(chunks[1], "[2/2]\n") {
		t.Fatalf("missing chunk prefix headers")
	}

	truncated := SplitText(longCJK, 4000, SplitModeTruncate, 5)
	if len(truncated) != 1 {
		t.Fatalf("expected 1 truncated message, got %d", len(truncated))
	}
	if rc := utf8.RuneCountInString(truncated[0]); rc > 4000 {
		t.Fatalf("truncated message exceeded 4000 runes: %d", rc)
	}
	if !strings.Contains(truncated[0], "内容过长已截断") {
		t.Fatalf("expected clear truncation notice, got tail: %q", truncated[0][len(truncated[0])-60:])
	}
}

func TestDeliverClawBotSemantics(t *testing.T) {
	t.Parallel()

	t.Run("multi-chunk delivery succeeds with proper iLink auth headers", func(t *testing.T) {
		var count atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/ilink/bot/sendmessage" {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("AuthorizationType") != "ilink_bot_token" || r.Header.Get("Authorization") != "Bearer bot-tok-1" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.Header.Get("X-WECHAT-UIN") == "" {
				http.Error(w, "missing uin", http.StatusBadRequest)
				return
			}
			var body struct {
				Msg struct {
					FromUserID   string `json:"from_user_id"`
					ToUserID     string `json:"to_user_id"`
					ContextToken string `json:"context_token"`
					ItemList     []struct {
						TextItem struct {
							Text string `json:"text"`
						} `json:"text_item"`
					} `json:"item_list"`
				} `json:"msg"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			if body.Msg.FromUserID != "bot-1@im.bot" || body.Msg.ToUserID != "peer-9@im.wechat" || body.Msg.ContextToken != "ctx-7" {
				http.Error(w, "field mismatch", http.StatusBadRequest)
				return
			}
			n := count.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ret": 0, "msg_id": "ilink-msg-" + string(rune('0'+n))})
		}))
		defer srv.Close()

		c := NewClient()
		r := c.Deliver(context.Background(), Config{
			BaseURL:             srv.URL,
			IlinkBotID:          "bot-1@im.bot",
			TargetUserID:        "peer-9@im.wechat",
			ContextToken:        "ctx-7",
			MaxChunkRunes:       400,
			SplitMode:           SplitModeChunk,
			AllowInsecureHTTP:   true,
			AllowPrivateNetwork: true,
		}, Secrets{BotToken: "bot-tok-1"}, Message{
			OperationID:    "op-1",
			IdempotencyKey: "idemp-1",
			Scope:          "workspace",
			WorkspaceName:  "研发工作区",
			Severity:       "warning",
			ActionRequired: true,
			Title:          "审批提醒",
			Summary:        strings.Repeat("这是一段用于验证安全分片发送的中文内容。", 40),
		})
		if r.Status != StatusDelivered || count.Load() < 2 {
			t.Fatalf("expected multi-chunk delivered, got receipt=%+v chunks=%d", r, count.Load())
		}
	})

	t.Run("session expired ret -14 maps to rejected session_expired", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"ret": -14, "errmsg": "session expired"})
		}))
		defer srv.Close()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			BaseURL: srv.URL, IlinkBotID: "bot-1", TargetUserID: "user-1",
			AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{BotToken: "expired"}, "console", "", "")
		if r.Status != StatusRejected || r.ErrorCode != "session_expired" || r.Retryable {
			t.Fatalf("want rejected session_expired, got %+v", r)
		}
	})

	t.Run("timeout maps to unknown (C-07)", func(t *testing.T) {
		block := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			<-block
			w.WriteHeader(http.StatusOK)
		}))
		defer func() {
			close(block)
			srv.Close()
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancel()
		c := NewClient()
		r := c.TestSend(ctx, Config{
			BaseURL: srv.URL, IlinkBotID: "bot-1", TargetUserID: "user-1",
			AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{BotToken: "tok"}, "console", "", "")
		if r.Status != StatusUnknown || r.Retryable || r.ErrorCode != "transport_timeout" {
			t.Fatalf("want unknown transport_timeout, got %+v", r)
		}
	})

	t.Run("partial chunk failure maps to unknown (C-07)", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"ret": 0, "msg_id": "chunk-1-ok"})
				return
			}
			http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		c := NewClient()
		r := c.Deliver(context.Background(), Config{
			BaseURL: srv.URL, IlinkBotID: "bot-1", TargetUserID: "user-1",
			MaxChunkRunes: 250, SplitMode: SplitModeChunk,
			AllowInsecureHTTP: true, AllowPrivateNetwork: true,
		}, Secrets{BotToken: "tok"}, Message{
			OperationID: "op-partial",
			Title:       "分片测试",
			Summary:     strings.Repeat("甲乙丙丁戊己庚辛壬癸", 40),
		})
		if r.Status != StatusUnknown || r.ErrorCode != "partial_chunk_delivery" || r.Retryable {
			t.Fatalf("want unknown partial_chunk_delivery, got %+v", r)
		}
	})
}
