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
	"github.com/abworks-dev/aboard-plugins/plugins/notification/webhook/channel"
)

func TestWebhookSDKConformance(t *testing.T) {
	t.Parallel()

	secret := "whsec_conformance_secret_987654"
	var sawSig bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Aboard-Signature-256") == channel.ComputeSignature(secret, r.Header.Get("X-Aboard-Timestamp"), body) {
			sawSig = true
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"ok-1"}`))
	}))
	defer srv.Close()

	validCfg, _ := json.Marshal(channel.Config{
		URL:                 srv.URL,
		Method:              "POST",
		TimeoutSeconds:      5,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	invalidCfg, _ := json.Marshal(channel.Config{
		URL: "http://169.254.169.254/latest/meta-data",
	})

	err := testkit.VerifyChannel(context.Background(), newWorker(), testkit.VerifyOptions{
		ValidConfig:   validCfg,
		InvalidConfig: invalidCfg,
		SecretKeys:    []string{"signingSecret"},
		Secrets:       map[string]string{"signingSecret": secret},
	})
	if err != nil {
		t.Fatalf("VerifyChannel failed: %v", err)
	}
	if !sawSig {
		t.Fatalf("expected valid HMAC signature during conformance test")
	}
}

func TestWebhookWireUnknownAndSecretScrubbing(t *testing.T) {
	t.Parallel()

	secret := "super_secret_token_do_not_echo_999"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("upstream exploded with " + secret))
	}))
	defer srv.Close()

	cfg, _ := json.Marshal(channel.Config{
		URL:                 srv.URL,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	req := testkit.SampleDeliverRequest(notification.ScopeWorkspace, cfg, map[string]string{"bearerToken": secret})
	receipt, hostErr, serveErr := testkit.Deliver(context.Background(), newWorker(), req)
	if hostErr != nil || serveErr != nil {
		t.Fatalf("expected clean wire receipt, got hostErr=%v serveErr=%v", hostErr, serveErr)
	}
	if receipt.Status != notification.StatusUnknown || receipt.Retryable {
		t.Fatalf("expected unknown non-retryable receipt on 502, got %+v", receipt)
	}
	if err := notification.CheckNoSecretLeak(receipt.ErrorMessage, req.Secrets); err != nil {
		t.Fatalf("secret leaked in receipt errorMessage: %v", err)
	}
}

func TestWebhookNativeWorkerSubprocess(t *testing.T) {
	worker := os.Getenv("ABOARD_NOTIFICATION_TEST_WORKER")
	if worker == "" {
		t.Skip("set ABOARD_NOTIFICATION_TEST_WORKER to probe a packaged native worker binary")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"messageId":"subproc-webhook-1"}`))
	}))
	defer srv.Close()

	desc := runSubprocessCall(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (notification.DescribeResponse, error) {
		return notification.ExchangeDescribe(ctx, r, w, testkit.DefaultOperationID)
	})
	if desc.ChannelType != "webhook" || desc.Scope != notification.ScopeBoth {
		t.Fatalf("unexpected describe: %+v", desc)
	}

	cfg, _ := json.Marshal(channel.Config{
		URL:                 srv.URL,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	receipt := runSubprocessCall(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (notification.DeliveryReceipt, error) {
		return notification.ExchangeDeliver(ctx, r, w, testkit.DefaultOperationID, testkit.SampleDeliverRequest(notification.ScopeConsole, cfg, nil))
	})
	if receipt.Status != notification.StatusDelivered || receipt.RemoteMessageID != "subproc-webhook-1" {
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
