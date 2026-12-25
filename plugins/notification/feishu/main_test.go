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
	"github.com/abworks-dev/aboard-plugins/plugins/notification/feishu/channel"
)

func TestFeishuSDKConformanceWebhookAndApp(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hook":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "success"})
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "t-feishu-ok", "expire": 7200})
		case "/open-apis/im/v1/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_conformance_1"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Webhook mode conformance
	whCfg, _ := json.Marshal(channel.Config{
		Mode:                channel.ModeWebhook,
		WebhookURL:          srv.URL + "/hook",
		MsgFormat:           channel.FormatInteractive,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	badCfg, _ := json.Marshal(channel.Config{Mode: channel.ModeWebhook})

	worker := newWorker()
	if err := testkit.VerifyChannel(context.Background(), worker, testkit.VerifyOptions{
		ValidConfig:   whCfg,
		InvalidConfig: badCfg,
		SecretKeys:    []string{"signingSecret"},
		Secrets:       map[string]string{"signingSecret": "feishu_wh_secret_12345"},
	}); err != nil {
		t.Fatalf("VerifyChannel (webhook) failed: %v", err)
	}

	// 2. App mode conformance + ProbeAuth
	appCfg, _ := json.Marshal(channel.Config{
		Mode:                channel.ModeApp,
		AppID:               "cli_conformance",
		ReceiveIDType:       "chat_id",
		ReceiveID:           "oc_chat_1",
		APIBaseURL:          srv.URL,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	if err := testkit.VerifyChannel(context.Background(), worker, testkit.VerifyOptions{
		ValidConfig:   appCfg,
		InvalidConfig: badCfg,
		SecretKeys:    []string{"appSecret"},
		Secrets:       map[string]string{"appSecret": "feishu_app_secret_12345"},
	}); err != nil {
		t.Fatalf("VerifyChannel (app) failed: %v", err)
	}

	authResp, hErr, sErr := testkit.ProbeAuth(context.Background(), worker, testkit.SampleProbeAuthRequest(notification.ScopeWorkspace, appCfg, map[string]string{"appSecret": "feishu_app_secret_12345"}))
	if hErr != nil || sErr != nil {
		t.Fatalf("ProbeAuth failed: host=%v serve=%v", hErr, sErr)
	}
	if authResp.Status != notification.AuthStatusValid || authResp.AccountLabel != "FeishuApp:cli_conformance" {
		t.Fatalf("unexpected ProbeAuth: %+v", authResp)
	}
}

func TestFeishuNativeWorkerSubprocess(t *testing.T) {
	worker := os.Getenv("ABOARD_NOTIFICATION_TEST_WORKER")
	if worker == "" {
		t.Skip("set ABOARD_NOTIFICATION_TEST_WORKER to probe a packaged native worker binary")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "success"})
	}))
	defer srv.Close()

	desc := runSubprocessCall(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (notification.DescribeResponse, error) {
		return notification.ExchangeDescribe(ctx, r, w, testkit.DefaultOperationID)
	})
	if desc.ChannelType != "feishu" || desc.Scope != notification.ScopeBoth {
		t.Fatalf("unexpected describe: %+v", desc)
	}

	cfg, _ := json.Marshal(channel.Config{
		Mode:                channel.ModeWebhook,
		WebhookURL:          srv.URL,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	receipt := runSubprocessCall(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (notification.DeliveryReceipt, error) {
		return notification.ExchangeDeliver(ctx, r, w, testkit.DefaultOperationID, testkit.SampleDeliverRequest(notification.ScopeConsole, cfg, nil))
	})
	if receipt.Status != notification.StatusDelivered {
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
