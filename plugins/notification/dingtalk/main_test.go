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
	"github.com/abworks-dev/aboard-plugins/plugins/notification/dingtalk/channel"
)

func TestDingTalkSDKConformanceAndSecretScrubbing(t *testing.T) {
	t.Parallel()

	token := "dt_conformance_token_0123456789"
	signingSecret := "SECconformance_signing_secret_012345"
	var sawSigned bool

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robot/send":
			if r.URL.Query().Get("access_token") == token && r.URL.Query().Get("sign") != "" && r.URL.Query().Get("timestamp") != "" {
				sawSigned = true
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "errmsg": "ok"})
		case "/502":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("upstream failed with " + token + " and " + signingSecret))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	worker := newWorker()
	worker.client.HTTPClient = srv.Client()

	validCfg, _ := json.Marshal(channel.Config{
		WebhookURL:          srv.URL + "/robot/send",
		MsgFormat:           channel.FormatMarkdown,
		AllowCustomHost:     true,
		AllowPrivateNetwork: true,
	})
	invalidCfg, _ := json.Marshal(channel.Config{
		WebhookURL: "http://169.254.169.254/latest/meta-data",
	})

	if err := testkit.VerifyChannel(context.Background(), worker, testkit.VerifyOptions{
		ValidConfig:   validCfg,
		InvalidConfig: invalidCfg,
		SecretKeys:    []string{"accessToken", "signingSecret"},
		Secrets: map[string]string{
			"accessToken":   token,
			"signingSecret": signingSecret,
		},
	}); err != nil {
		t.Fatalf("VerifyChannel failed: %v", err)
	}
	if !sawSigned {
		t.Fatalf("expected signed DingTalk request during conformance test")
	}

	// Weak signingSecret must fail validate_config without echoing the secret.
	weakReq := testkit.SampleValidateConfigRequest(notification.ScopeWorkspace, validCfg, []string{"accessToken", "signingSecret"})
	weakReq.Secrets = map[string]string{"accessToken": token, "signingSecret": "bad_weak_secret_without_prefix"}
	weakResp, hErr, sErr := testkit.ValidateConfig(context.Background(), worker, weakReq)
	if hErr != nil || sErr != nil || weakResp.Valid {
		t.Fatalf("expected weak signingSecret rejection, got resp=%+v hErr=%v sErr=%v", weakResp, hErr, sErr)
	}

	// Wire-level secret scrubbing on HTTP 502.
	cfg502, _ := json.Marshal(channel.Config{
		WebhookURL:          srv.URL + "/502",
		AllowCustomHost:     true,
		AllowPrivateNetwork: true,
	})
	req502 := testkit.SampleDeliverRequest(notification.ScopeWorkspace, cfg502, map[string]string{
		"accessToken":   token,
		"signingSecret": signingSecret,
	})
	receipt, hErr, sErr := testkit.Deliver(context.Background(), worker, req502)
	if hErr != nil || sErr != nil {
		t.Fatalf("expected clean wire receipt on 502, got hErr=%v sErr=%v", hErr, sErr)
	}
	if receipt.Status != notification.StatusUnknown || receipt.Retryable {
		t.Fatalf("expected unknown non-retryable receipt on 502, got %+v", receipt)
	}
	if err := notification.CheckNoSecretLeak(receipt.ErrorMessage, req502.Secrets); err != nil {
		t.Fatalf("secret leaked on wire: %v", err)
	}
}

func TestDingTalkNativeWorkerSubprocess(t *testing.T) {
	worker := os.Getenv("ABOARD_NOTIFICATION_TEST_WORKER")
	if worker == "" {
		t.Skip("set ABOARD_NOTIFICATION_TEST_WORKER to probe a packaged native worker binary")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "errmsg": "ok"})
	}))
	defer srv.Close()

	desc := runSubprocessCall(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (notification.DescribeResponse, error) {
		return notification.ExchangeDescribe(ctx, r, w, testkit.DefaultOperationID)
	})
	if desc.ChannelType != "dingtalk" || desc.Scope != notification.ScopeBoth {
		t.Fatalf("unexpected describe: %+v", desc)
	}

	cfg, _ := json.Marshal(channel.Config{
		WebhookURL:          srv.URL + "/robot/send",
		AllowCustomHost:     true,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	secrets := map[string]string{
		"accessToken":   "dt_subproc_token_0123456789abcd",
		"signingSecret": "SECsubproc_signing_secret_012345",
	}
	receipt := runSubprocessCall(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (notification.DeliveryReceipt, error) {
		return notification.ExchangeDeliver(ctx, r, w, testkit.DefaultOperationID, testkit.SampleDeliverRequest(notification.ScopeConsole, cfg, secrets))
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
