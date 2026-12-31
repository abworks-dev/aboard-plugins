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
	"github.com/abworks-dev/aboard-plugins/plugins/notification/bark/channel"
)

func TestBarkSDKConformanceAndDeviceKeyScrubbing(t *testing.T) {
	t.Parallel()

	deviceKey := "BarkConformanceKey_0123456789"
	var sawPush bool

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + deviceKey:
			sawPush = true
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success"})
		case "/502/" + deviceKey:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("bark upstream failed for /" + deviceKey))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	worker := newWorker()
	worker.client.HTTPClient = srv.Client()

	validCfg, _ := json.Marshal(channel.Config{
		ServerURL:           srv.URL,
		Group:               "AboardOps",
		Sound:               "minuet",
		Level:               channel.LevelAuto,
		AllowPrivateNetwork: true,
	})
	invalidCfg, _ := json.Marshal(channel.Config{
		ServerURL: "http://127.0.0.1:8080",
	})

	if err := testkit.VerifyChannel(context.Background(), worker, testkit.VerifyOptions{
		ValidConfig:   validCfg,
		InvalidConfig: invalidCfg,
		SecretKeys:    []string{"deviceKey"},
		Secrets:       map[string]string{"deviceKey": deviceKey},
	}); err != nil {
		t.Fatalf("VerifyChannel failed: %v", err)
	}
	if !sawPush {
		t.Fatalf("expected Bark push request during conformance test")
	}

	// Reject official api.day.app URL carrying embedded deviceKey path, mapped to serverUrl field.
	embeddedCfg, _ := json.Marshal(channel.Config{
		ServerURL: "https://api.day.app/MySecretDeviceKey123",
	})
	embeddedReq := testkit.SampleValidateConfigRequest(notification.ScopeWorkspace, embeddedCfg, []string{"deviceKey"})
	embeddedReq.Secrets = map[string]string{"deviceKey": "MySecretDeviceKey123"}
	embeddedResp, hErr, sErr := testkit.ValidateConfig(context.Background(), worker, embeddedReq)
	if hErr != nil || sErr != nil || embeddedResp.Valid || len(embeddedResp.Issues) == 0 || embeddedResp.Issues[0].Field != "serverUrl" {
		t.Fatalf("expected serverUrl rejection for embedded api.day.app path, got resp=%+v hErr=%v sErr=%v", embeddedResp, hErr, sErr)
	}

	// Wire-level deviceKey scrubbing on HTTP 502.
	cfg502, _ := json.Marshal(channel.Config{
		ServerURL:           srv.URL + "/502",
		AllowPrivateNetwork: true,
	})
	req502 := testkit.SampleDeliverRequest(notification.ScopeWorkspace, cfg502, map[string]string{"deviceKey": deviceKey})
	receipt, hErr, sErr := testkit.Deliver(context.Background(), worker, req502)
	if hErr != nil || sErr != nil {
		t.Fatalf("expected clean wire receipt on 502, got hErr=%v sErr=%v", hErr, sErr)
	}
	if receipt.Status != notification.StatusUnknown || receipt.Retryable {
		t.Fatalf("expected unknown non-retryable receipt on 502, got %+v", receipt)
	}
	if err := notification.CheckNoSecretLeak(receipt.ErrorMessage, req502.Secrets); err != nil {
		t.Fatalf("deviceKey leaked on wire: %v", err)
	}
}

func TestBarkNativeWorkerSubprocess(t *testing.T) {
	worker := os.Getenv("ABOARD_NOTIFICATION_TEST_WORKER")
	if worker == "" {
		t.Skip("set ABOARD_NOTIFICATION_TEST_WORKER to probe a packaged native worker binary")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success"})
	}))
	defer srv.Close()

	desc := runSubprocessCall(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (notification.DescribeResponse, error) {
		return notification.ExchangeDescribe(ctx, r, w, testkit.DefaultOperationID)
	})
	if desc.ChannelType != "bark" || desc.Scope != notification.ScopeBoth {
		t.Fatalf("unexpected describe: %+v", desc)
	}

	cfg, _ := json.Marshal(channel.Config{
		ServerURL:           srv.URL,
		AllowInsecureHTTP:   true,
		AllowPrivateNetwork: true,
	})
	secrets := map[string]string{"deviceKey": "BarkSubprocessKey_0123456789"}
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
