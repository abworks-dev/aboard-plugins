package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abworks-dev/aboard-host/pluginsdk/notification"
	"github.com/abworks-dev/aboard-host/pluginsdk/notification/testkit"
	"github.com/abworks-dev/aboard-plugins/plugins/notification/email/channel"
)

func startSimpleMockSMTP(t *testing.T) (string, int, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer c.Close()
				rw := bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c))
				write := func(s string) {
					_, _ = rw.WriteString(s + "\r\n")
					_ = rw.Flush()
				}
				write("220 local.mock ESMTP")
				for {
					line, err := rw.ReadString('\n')
					if err != nil {
						return
					}
					u := strings.ToUpper(strings.TrimRight(line, "\r\n"))
					switch {
					case strings.HasPrefix(u, "EHLO"), strings.HasPrefix(u, "HELO"):
						write("250-local.mock")
						write("250 AUTH PLAIN")
					case strings.HasPrefix(u, "AUTH"):
						write("235 OK")
					case strings.HasPrefix(u, "MAIL FROM:"), strings.HasPrefix(u, "RCPT TO:"):
						write("250 OK")
					case u == "DATA":
						write("354 Go ahead")
						for {
							dl, err := rw.ReadString('\n')
							if err != nil {
								return
							}
							if dl == ".\r\n" || dl == ".\n" {
								break
							}
						}
						write("250 Queued")
					case u == "QUIT":
						write("221 Bye")
						return
					default:
						write("250 OK")
					}
				}
			}(conn)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", addr.Port, func() {
		_ = ln.Close()
		wg.Wait()
	}
}

func TestEmailSDKConformance(t *testing.T) {
	t.Parallel()

	host, port, cleanup := startSimpleMockSMTP(t)
	defer cleanup()

	validCfg, _ := json.Marshal(channel.Config{
		Host:               host,
		Port:               port,
		TLSMode:            channel.TLSModeNone,
		AllowInsecurePlain: true,
		AuthMode:           channel.AuthModePlain,
		Username:           "bot@example.com",
		From:               "bot@example.com",
		FromName:           "Aboard 通知",
		To:                 []string{"ops@example.com"},
	})
	invalidCfg, _ := json.Marshal(channel.Config{
		Host:     host,
		Port:     port,
		From:     "bot@example.com",
		FromName: "Bad\r\nBcc: evil@attacker.test",
		To:       []string{"ops@example.com"},
	})

	if err := testkit.VerifyChannel(context.Background(), newWorker(), testkit.VerifyOptions{
		ValidConfig:   validCfg,
		InvalidConfig: invalidCfg,
		SecretKeys:    []string{"password"},
		Secrets:       map[string]string{"password": "smtp-secret-password"},
	}); err != nil {
		t.Fatalf("VerifyChannel failed: %v", err)
	}
}

func TestEmailNativeWorkerSubprocess(t *testing.T) {
	worker := os.Getenv("ABOARD_NOTIFICATION_TEST_WORKER")
	if worker == "" {
		t.Skip("set ABOARD_NOTIFICATION_TEST_WORKER to probe a packaged native worker binary")
	}

	host, port, cleanup := startSimpleMockSMTP(t)
	defer cleanup()

	desc := runSubprocessCall(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (notification.DescribeResponse, error) {
		return notification.ExchangeDescribe(ctx, r, w, testkit.DefaultOperationID)
	})
	if desc.ChannelType != "email" || desc.Scope != notification.ScopeBoth {
		t.Fatalf("unexpected describe: %+v", desc)
	}

	cfg, _ := json.Marshal(channel.Config{
		Host:               host,
		Port:               port,
		TLSMode:            channel.TLSModeNone,
		AllowInsecurePlain: true,
		AuthMode:           channel.AuthModeNone,
		From:               "bot@example.com",
		To:                 []string{"ops@example.com"},
	})
	receipt := runSubprocessCall(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (notification.DeliveryReceipt, error) {
		return notification.ExchangeDeliver(ctx, r, w, testkit.DefaultOperationID, testkit.SampleDeliverRequest(notification.ScopeWorkspace, cfg, nil))
	})
	if receipt.Status != notification.StatusDelivered || receipt.RemoteMessageID == "" {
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
