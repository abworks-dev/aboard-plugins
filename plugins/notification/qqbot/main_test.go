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
	"github.com/abworks-dev/aboard-plugins/plugins/notification/qqbot/channel"
)

func TestQQBotSDKConformanceAndProbeAuth(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "qq-tok-conformance", "expires_in": "7200"})
		case "/v2/groups/GRP_01/messages":
			if r.Header.Get("Authorization") != "QQBot qq-tok-conformance" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "qq-msg-01"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	validCfg, _ := json.Marshal(channel.Config{
		AppID:               "1020001",
		TargetType:          channel.TargetGroup,
		GroupOpenID:         "GRP_01",
		AuthBaseURL:         srv.URL,
		APIBaseURL:          srv.URL,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	invalidCfg, _ := json.Marshal(channel.Config{
		AppID:      "1020001",
		TargetType: channel.TargetGroup,
	})

	worker := newWorker()
	if err := testkit.VerifyChannel(context.Background(), worker, testkit.VerifyOptions{
		ValidConfig:   validCfg,
		InvalidConfig: invalidCfg,
		SecretKeys:    []string{"clientSecret"},
		Secrets:       map[string]string{"clientSecret": "qq_secret_987654321"},
	}); err != nil {
		t.Fatalf("VerifyChannel failed: %v", err)
	}

	authResp, hErr, sErr := testkit.ProbeAuth(context.Background(), worker, testkit.SampleProbeAuthRequest(notification.ScopeConsole, validCfg, map[string]string{"clientSecret": "qq_secret_987654321"}))
	if hErr != nil || sErr != nil {
		t.Fatalf("ProbeAuth failed: host=%v serve=%v", hErr, sErr)
	}
	if authResp.Status != notification.AuthStatusValid || authResp.AccountLabel != "QQBot:1020001" {
		t.Fatalf("unexpected ProbeAuth response: %+v", authResp)
	}
}

func TestQQBotNativeWorkerSubprocess(t *testing.T) {
	worker := os.Getenv("ABOARD_NOTIFICATION_TEST_WORKER")
	if worker == "" {
		t.Skip("set ABOARD_NOTIFICATION_TEST_WORKER to probe a packaged native worker binary")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/getAppAccessToken" {
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-subproc", "expires_in": 3600})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "subproc-qq-1"})
	}))
	defer srv.Close()

	desc := runSubprocessCall(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (notification.DescribeResponse, error) {
		return notification.ExchangeDescribe(ctx, r, w, testkit.DefaultOperationID)
	})
	if desc.ChannelType != "qqbot" || !desc.HasCapability(notification.CapabilityProbeAuth) {
		t.Fatalf("unexpected describe: %+v", desc)
	}

	cfg, _ := json.Marshal(channel.Config{
		AppID:               "1020001",
		TargetType:          channel.TargetC2C,
		UserOpenID:          "USR_01",
		AuthBaseURL:         srv.URL,
		APIBaseURL:          srv.URL,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	receipt := runSubprocessCall(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (notification.DeliveryReceipt, error) {
		return notification.ExchangeDeliver(ctx, r, w, testkit.DefaultOperationID, testkit.SampleDeliverRequest(notification.ScopeWorkspace, cfg, map[string]string{"clientSecret": "sec-12345678"}))
	})
	if receipt.Status != notification.StatusDelivered || receipt.RemoteMessageID != "subproc-qq-1" {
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
