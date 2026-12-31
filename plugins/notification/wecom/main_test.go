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
	"github.com/abworks-dev/aboard-plugins/plugins/notification/wecom/channel"
)

func TestWeComSDKConformanceAndSecretScrubbing(t *testing.T) {
	t.Parallel()

	key := "693a91f6-7bbb-4bc4-97a0-0ec2sifa5bbb"
	var sawKey bool

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/webhook/send":
			if r.URL.Query().Get("key") == key {
				sawKey = true
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "errmsg": "ok"})
		case "/502":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("wecom upstream failed with key=" + key))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	worker := newWorker()
	worker.client.HTTPClient = srv.Client()

	validCfg, _ := json.Marshal(channel.Config{
		WebhookURL:          srv.URL + "/cgi-bin/webhook/send",
		MsgFormat:           channel.FormatMarkdown,
		AllowCustomHost:     true,
		AllowPrivateNetwork: true,
	})
	invalidCfg, _ := json.Marshal(channel.Config{
		WebhookURL: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=leaked-in-config",
	})

	if err := testkit.VerifyChannel(context.Background(), worker, testkit.VerifyOptions{
		ValidConfig:   validCfg,
		InvalidConfig: invalidCfg,
		SecretKeys:    []string{"webhookKey"},
		Secrets:       map[string]string{"webhookKey": key},
	}); err != nil {
		t.Fatalf("VerifyChannel failed: %v", err)
	}
	if !sawKey {
		t.Fatalf("expected WeCom webhookKey query param during conformance test")
	}

	// Missing secret must fail validate_config.
	missReq := testkit.SampleValidateConfigRequest(notification.ScopeConsole, validCfg, nil)
	missResp, hErr, sErr := testkit.ValidateConfig(context.Background(), worker, missReq)
	if hErr != nil || sErr != nil || missResp.Valid {
		t.Fatalf("expected missing webhookKey rejection, got resp=%+v hErr=%v sErr=%v", missResp, hErr, sErr)
	}

	// Wire-level secret scrubbing on HTTP 502.
	cfg502, _ := json.Marshal(channel.Config{
		WebhookURL:          srv.URL + "/502",
		AllowCustomHost:     true,
		AllowPrivateNetwork: true,
	})
	req502 := testkit.SampleDeliverRequest(notification.ScopeWorkspace, cfg502, map[string]string{"webhookKey": key})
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

func TestWeComNativeWorkerSubprocess(t *testing.T) {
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
	if desc.ChannelType != "wecom" || desc.Scope != notification.ScopeBoth {
		t.Fatalf("unexpected describe: %+v", desc)
	}

	cfg, _ := json.Marshal(channel.Config{
		WebhookURL:          srv.URL + "/cgi-bin/webhook/send",
		AllowCustomHost:     true,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	secrets := map[string]string{"webhookKey": "693a91f6-7ccc-4bc4-97a0-0ec2sifa5ccc"}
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
