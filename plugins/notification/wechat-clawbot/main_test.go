package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/abworks-dev/aboard-host/pluginsdk/notification"
	"github.com/abworks-dev/aboard-host/pluginsdk/notification/testkit"
	"github.com/abworks-dev/aboard-plugins/plugins/notification/wechat-clawbot/channel"
)

func TestWeChatClawBotSDKConformanceAndQRBind(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ilink/bot/get_bot_qrcode":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":                0,
				"qrcode":             "qr-session-777",
				"qrcode_img_content": "https://ilinkai.weixin.qq.com/qr/777",
				"expires_in":         300,
			})
		case "/ilink/bot/get_qrcode_status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":           0,
				"status":        "confirmed",
				"bot_token":     "ilink_bot_secret_value_abc",
				"ilink_bot_id":  "bot-777@im.bot",
				"baseurl":       "https://ilinkai.weixin.qq.com",
				"ilink_user_id": "owner-777@im.wechat",
			})
		case "/ilink/bot/sendmessage":
			_ = json.NewEncoder(w).Encode(map[string]any{"ret": 0, "msg_id": "ilink-ok-777"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	validCfg, _ := json.Marshal(channel.Config{
		BaseURL:             srv.URL,
		IlinkBotID:          "bot-777@im.bot",
		TargetUserID:        "owner-777@im.wechat",
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	invalidCfg, _ := json.Marshal(channel.Config{
		BaseURL: "http://127.0.0.1:9999",
	})

	worker := newWorker()
	if err := testkit.VerifyChannel(context.Background(), worker, testkit.VerifyOptions{
		ValidConfig:   validCfg,
		InvalidConfig: invalidCfg,
		SecretKeys:    []string{"botToken"},
		Secrets:       map[string]string{"botToken": "ilink_bot_secret_value_abc"},
	}); err != nil {
		t.Fatalf("VerifyChannel failed: %v", err)
	}

	// Verify QR init + QR status keep botToken strictly in SecretUpdates (never ConfigUpdates!).
	qrCfg, _ := json.Marshal(channel.Config{
		BaseURL:             srv.URL,
		AllowPendingBind:    true,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	qrInit, hErr, sErr := testkit.QRInit(context.Background(), worker, testkit.SampleQRInitRequest(notification.ScopeConsole, qrCfg, nil))
	if hErr != nil || sErr != nil {
		t.Fatalf("QRInit failed: host=%v serve=%v", hErr, sErr)
	}
	if qrInit.SessionID != "qr-session-777" {
		t.Fatalf("unexpected QRInit: %+v", qrInit)
	}

	qrStatus, hErr, sErr := testkit.QRStatus(context.Background(), worker, testkit.SampleQRStatusRequest(notification.ScopeConsole, qrCfg, nil, qrInit.SessionID))
	if hErr != nil || sErr != nil {
		t.Fatalf("QRStatus failed: host=%v serve=%v", hErr, sErr)
	}
	if qrStatus.Status != notification.QRStatusConfirmed ||
		qrStatus.SecretUpdates["botToken"] != "ilink_bot_secret_value_abc" ||
		qrStatus.ConfigUpdates["ilinkBotId"] != "bot-777@im.bot" {
		t.Fatalf("unexpected QRStatus: %+v", qrStatus)
	}
	if _, leaked := qrStatus.ConfigUpdates["botToken"]; leaked {
		t.Fatalf("botToken must never appear in ConfigUpdates")
	}
}

func TestWeChatClawBotNativeWorkerSubprocess(t *testing.T) {
	worker := os.Getenv("ABOARD_NOTIFICATION_TEST_WORKER")
	if worker == "" {
		t.Skip("set ABOARD_NOTIFICATION_TEST_WORKER to probe a packaged native worker binary")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ret": 0, "msg_id": "subproc-ilink-1"})
	}))
	defer srv.Close()

	desc := runSubprocessCall(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (notification.DescribeResponse, error) {
		return notification.ExchangeDescribe(ctx, r, w, testkit.DefaultOperationID)
	})
	if desc.ChannelType != "wechat-clawbot" || !desc.HasCapability(notification.CapabilityQRInit) {
		t.Fatalf("unexpected describe: %+v", desc)
	}

	cfg, _ := json.Marshal(channel.Config{
		BaseURL:             srv.URL,
		IlinkBotID:          "bot-1@im.bot",
		TargetUserID:        "user-1@im.wechat",
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	receipt := runSubprocessCall(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (notification.DeliveryReceipt, error) {
		return notification.ExchangeDeliver(ctx, r, w, testkit.DefaultOperationID, testkit.SampleDeliverRequest(notification.ScopeWorkspace, cfg, map[string]string{"botToken": "tok-12345678"}))
	})
	if receipt.Status != notification.StatusDelivered || receipt.RemoteMessageID != "subproc-ilink-1" {
		t.Fatalf("unexpected subprocess deliver receipt: %+v", receipt)
	}
}

func runSubprocessCall[T any](t *testing.T, worker string, call func(context.Context, io.Reader, io.Writer) (T, error)) T {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, worker)
	if sysRoot := os.Getenv("SystemRoot"); sysRoot != "" {
		cmd.Env = []string{"SystemRoot=" + sysRoot}
	} else {
		cmd.Env = []string{}
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	res, err := call(ctx, stdout, stdin)
	if err != nil {
		t.Fatalf("subprocess exchange failed: %v", err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := stdout.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("expected EOF after result, got n=%d err=%v", n, err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("worker exit failed: %v", err)
	}
	return res
}
