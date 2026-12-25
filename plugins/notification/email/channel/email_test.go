package channel

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"fmt"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestValidateEmailConfigAndHeaderInjection(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{
			name: "valid starttls plain",
			cfg: Config{
				Host: "smtp.example.com", Port: 587, TLSMode: TLSModeStartTLS,
				AuthMode: AuthModePlain, Username: "bot@example.com",
				From: "bot@example.com", FromName: "Aboard 通知",
				To: []string{"alice@example.com"}, CC: []string{"bob@example.com"},
			},
		},
		{
			name: "tls none blocked unless opted in",
			cfg: Config{
				Host: "127.0.0.1", Port: 2525, TLSMode: TLSModeNone,
				AuthMode: AuthModeNone, From: "bot@example.com", To: []string{"a@example.com"},
			},
			wantErr: "allowInsecurePlain",
		},
		{
			name: "crlf injection in fromName rejected",
			cfg: Config{
				Host: "smtp.example.com", Port: 587, AuthMode: AuthModeNone,
				From: "bot@example.com", FromName: "Aboard\r\nBcc: evil@attacker.test",
				To: []string{"a@example.com"},
			},
			wantErr: "fromName",
		},
		{
			name: "crlf injection in to address rejected",
			cfg: Config{
				Host: "smtp.example.com", Port: 587, AuthMode: AuthModeNone,
				From: "bot@example.com", To: []string{"a@example.com\r\nRCPT TO:<evil@attacker.test>"},
			},
			wantErr: "to[0]",
		},
		{
			name: "crlf injection in subjectPrefix rejected",
			cfg: Config{
				Host: "smtp.example.com", Port: 587, AuthMode: AuthModeNone,
				From: "bot@example.com", To: []string{"a@example.com"},
				SubjectPrefix: "[Aboard]\nX-Injected: 1",
			},
			wantErr: "subjectPrefix",
		},
		{
			name: "angle bracket smuggling in recipient rejected",
			cfg: Config{
				Host: "smtp.example.com", Port: 587, AuthMode: AuthModeNone,
				From: "bot@example.com", To: []string{"Alice <a@example.com>"},
			},
			wantErr: "bare email address",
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

func TestBuildMIMEUTF8AndXSSProtection(t *testing.T) {
	t.Parallel()

	cfg := Config{
		Host: "smtp.example.com", Port: 587, AuthMode: AuthModeNone,
		From: "notify@example.com", FromName: "Aboard 通知中心",
		To: []string{"ops@example.com"}, CC: []string{"lead@example.com"},
	}
	msgID, raw, err := BuildMIME(cfg, Message{
		OperationID:    "op-email-1",
		NotificationID: "n-email-1",
		Scope:          "workspace",
		WorkspaceName:  "财务 <测试>",
		Severity:       "critical",
		ActionRequired: true,
		Title:          "审批提醒\r\nBcc: evil@example.com",
		Summary:        "<script>alert(1)</script>\n请处理审批。",
		DeepLink:       "https://aboard.example.com/ws/1/approvals/9",
		CreatedAt:      "2026-12-25T10:00:00Z",
	}, time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("BuildMIME failed: %v", err)
	}
	if !strings.HasPrefix(msgID, "<") || !strings.HasSuffix(msgID, "@example.com>") {
		t.Fatalf("unexpected Message-ID: %s", msgID)
	}
	text := string(raw)
	// Ensure injected Bcc never appears as its own header line.
	headerSection := strings.SplitN(text, "\r\n\r\n", 2)[0]
	for _, line := range strings.Split(headerSection, "\r\n") {
		if strings.HasPrefix(strings.ToLower(line), "bcc:") {
			t.Fatalf("header injection leaked Bcc header: %s", line)
		}
	}
	if !strings.Contains(headerSection, "=?utf-8?q?") {
		t.Fatalf("expected RFC 2047 UTF-8 Q-encoding in headers:\n%s", headerSection)
	}
	if !strings.Contains(text, "multipart/alternative") || !strings.Contains(text, "text/plain; charset=utf-8") || !strings.Contains(text, "text/html; charset=utf-8") {
		t.Fatalf("missing multipart text/plain + text/html parts")
	}

	// Verify HTML escaping in built HTML body.
	htmlDoc := buildHTMLBody(Message{
		Title:   "<img src=x onerror=alert(1)>",
		Summary: "<script>alert(1)</script>",
	})
	if strings.Contains(htmlDoc, "<script>") || strings.Contains(htmlDoc, "<img src=x") {
		t.Fatalf("HTML template failed to escape untrusted input: %s", htmlDoc)
	}
}

type mockSMTPBehavior struct {
	tlsConfig       *tls.Config
	implicitTLS     bool
	supportStartTLS bool
	expectAuthMode  string
	expectUser      string
	expectPass      string
	rejectAuth      bool
	rejectRcpt      bool
	dropAfterData   bool
	hangAfterData   time.Duration
}

type mockSMTPCapture struct {
	mu       sync.Mutex
	mailFrom string
	rcptTo   []string
	data     string
	authUsed string
	usedTLS  bool
}

func startMockSMTPServer(t *testing.T, beh mockSMTPBehavior) (string, int, *mockSMTPCapture, func()) {
	t.Helper()
	var ln net.Listener
	var err error
	if beh.implicitTLS {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", beh.tlsConfig)
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatalf("mock SMTP listen failed: %v", err)
	}
	cap := &mockSMTPCapture{}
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
				handleMockSMTPConn(c, beh, cap)
			}(conn)
		}
	}()
	tcpAddr := ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", tcpAddr.Port, cap, func() {
		_ = ln.Close()
		wg.Wait()
	}
}

func handleMockSMTPConn(conn net.Conn, beh mockSMTPBehavior, cap *mockSMTPCapture) {
	if beh.implicitTLS {
		cap.mu.Lock()
		cap.usedTLS = true
		cap.mu.Unlock()
	}
	rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
	writeLine := func(line string) {
		_, _ = rw.WriteString(line + "\r\n")
		_ = rw.Flush()
	}
	writeLine("220 mock.smtp.local ESMTP ready")

	for {
		line, err := rw.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(cmd)

		switch {
		case strings.HasPrefix(upper, "EHLO") || strings.HasPrefix(upper, "HELO"):
			writeLine("250-mock.smtp.local")
			if beh.supportStartTLS && !cap.usedTLS {
				writeLine("250-STARTTLS")
			}
			writeLine("250 AUTH PLAIN LOGIN")
		case upper == "STARTTLS":
			writeLine("220 Ready to start TLS")
			tlsConn := tls.Server(conn, beh.tlsConfig)
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			conn = tlsConn
			rw = bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
			cap.mu.Lock()
			cap.usedTLS = true
			cap.mu.Unlock()
		case strings.HasPrefix(upper, "AUTH PLAIN"):
			cap.mu.Lock()
			cap.authUsed = "PLAIN"
			cap.mu.Unlock()
			parts := strings.SplitN(cmd, " ", 3)
			if beh.rejectAuth || len(parts) < 3 {
				writeLine("535 5.7.8 Authentication credentials invalid")
				continue
			}
			decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(parts[2]))
			if err != nil || string(decoded) != "\x00"+beh.expectUser+"\x00"+beh.expectPass {
				writeLine("535 5.7.8 Authentication credentials invalid")
				continue
			}
			writeLine("235 2.7.0 Authentication successful")
		case upper == "AUTH LOGIN":
			cap.mu.Lock()
			cap.authUsed = "LOGIN"
			cap.mu.Unlock()
			writeLine("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
			uLine, err := rw.ReadString('\n')
			if err != nil {
				return
			}
			uDec, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(uLine))
			writeLine("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
			pLine, err := rw.ReadString('\n')
			if err != nil {
				return
			}
			pDec, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(pLine))
			if beh.rejectAuth || string(uDec) != beh.expectUser || string(pDec) != beh.expectPass {
				writeLine("535 5.7.8 Authentication credentials invalid")
				continue
			}
			writeLine("235 2.7.0 Authentication successful")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			cap.mu.Lock()
			cap.mailFrom = strings.TrimSpace(cmd[len("MAIL FROM:"):])
			cap.mu.Unlock()
			writeLine("250 OK")
		case strings.HasPrefix(upper, "RCPT TO:"):
			if beh.rejectRcpt {
				writeLine("550 5.1.1 User unknown")
				continue
			}
			cap.mu.Lock()
			cap.rcptTo = append(cap.rcptTo, strings.TrimSpace(cmd[len("RCPT TO:"):]))
			cap.mu.Unlock()
			writeLine("250 OK")
		case upper == "DATA":
			writeLine("354 End data with <CR><LF>.<CR><LF>")
			var dataBuf strings.Builder
			for {
				dLine, err := rw.ReadString('\n')
				if err != nil {
					return
				}
				if dLine == ".\r\n" || dLine == ".\n" {
					break
				}
				dataBuf.WriteString(dLine)
			}
			cap.mu.Lock()
			cap.data = dataBuf.String()
			cap.mu.Unlock()
			if beh.dropAfterData {
				return
			}
			if beh.hangAfterData > 0 {
				time.Sleep(beh.hangAfterData)
			}
			writeLine("250 2.0.0 Ok: queued")
		case upper == "QUIT":
			writeLine("221 Bye")
			return
		default:
			writeLine(fmt.Sprintf("500 Unrecognized command: %s", cmd))
		}
	}
}

func makeSelfSignedTLSConfig(t *testing.T) *tls.Config {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}},
	}
}

func TestSMTPDeliverStartTLSImplicitTLSAndLoginAuth(t *testing.T) {
	t.Parallel()
	tlsCfg := makeSelfSignedTLSConfig(t)

	t.Run("STARTTLS + LOGIN auth delivers cleanly", func(t *testing.T) {
		host, port, cap, cleanup := startMockSMTPServer(t, mockSMTPBehavior{
			tlsConfig:       tlsCfg,
			supportStartTLS: true,
			expectUser:      "notify@example.com",
			expectPass:      "smtp-secret-1",
		})
		defer cleanup()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			Host: host, Port: port, TLSMode: TLSModeStartTLS,
			AuthMode: AuthModeLogin, Username: "notify@example.com",
			From: "notify@example.com", FromName: "Aboard 通知",
			To: []string{"alice@example.com"}, CC: []string{"bob@example.com"},
			InsecureSkipVerify: true,
		}, Secrets{Password: "smtp-secret-1"}, "workspace", "ws-1", "研发工作区")
		if r.Status != StatusDelivered || r.RemoteMessageID == "" {
			t.Fatalf("expected delivered, got %+v", r)
		}
		cap.mu.Lock()
		defer cap.mu.Unlock()
		if !cap.usedTLS || cap.authUsed != "LOGIN" || len(cap.rcptTo) != 2 {
			t.Fatalf("unexpected SMTP session: tls=%v auth=%s rcpt=%v", cap.usedTLS, cap.authUsed, cap.rcptTo)
		}
	})

	t.Run("Implicit TLS (SMTPS) + PLAIN auth delivers cleanly", func(t *testing.T) {
		host, port, cap, cleanup := startMockSMTPServer(t, mockSMTPBehavior{
			tlsConfig:   tlsCfg,
			implicitTLS: true,
			expectUser:  "notify@example.com",
			expectPass:  "smtp-secret-2",
		})
		defer cleanup()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			Host: host, Port: port, TLSMode: TLSModeImplicit,
			AuthMode: AuthModePlain, Username: "notify@example.com",
			From: "notify@example.com", To: []string{"alice@example.com"},
			InsecureSkipVerify: true,
		}, Secrets{Password: "smtp-secret-2"}, "console", "", "")
		if r.Status != StatusDelivered {
			t.Fatalf("expected delivered over implicit TLS, got %+v", r)
		}
		cap.mu.Lock()
		defer cap.mu.Unlock()
		if !cap.usedTLS || cap.authUsed != "PLAIN" {
			t.Fatalf("expected TLS+PLAIN, got tls=%v auth=%s", cap.usedTLS, cap.authUsed)
		}
	})
}

func TestSMTPErrorAndUnknownSemantics(t *testing.T) {
	t.Parallel()

	t.Run("535 auth failure rejected non-retryable", func(t *testing.T) {
		host, port, _, cleanup := startMockSMTPServer(t, mockSMTPBehavior{rejectAuth: true})
		defer cleanup()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			Host: host, Port: port, TLSMode: TLSModeNone, AllowInsecurePlain: true,
			AuthMode: AuthModePlain, Username: "u@example.com",
			From: "u@example.com", To: []string{"a@example.com"},
		}, Secrets{Password: "wrong"}, "console", "", "")
		if r.Status != StatusRejected || r.Retryable || r.ErrorCode != "smtp_auth_failed" {
			t.Fatalf("want rejected smtp_auth_failed, got %+v", r)
		}
	})

	t.Run("550 unknown recipient rejected", func(t *testing.T) {
		host, port, _, cleanup := startMockSMTPServer(t, mockSMTPBehavior{rejectRcpt: true})
		defer cleanup()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			Host: host, Port: port, TLSMode: TLSModeNone, AllowInsecurePlain: true,
			AuthMode: AuthModeNone, From: "u@example.com", To: []string{"missing@example.com"},
		}, Secrets{}, "console", "", "")
		if r.Status != StatusRejected || r.Retryable || r.ErrorCode != "smtp_550" {
			t.Fatalf("want rejected smtp_550, got %+v", r)
		}
	})

	t.Run("EOF after DATA transmission returns unknown (C-07)", func(t *testing.T) {
		host, port, _, cleanup := startMockSMTPServer(t, mockSMTPBehavior{dropAfterData: true})
		defer cleanup()

		c := NewClient()
		r := c.TestSend(context.Background(), Config{
			Host: host, Port: port, TLSMode: TLSModeNone, AllowInsecurePlain: true,
			AuthMode: AuthModeNone, From: "u@example.com", To: []string{"a@example.com"},
		}, Secrets{}, "console", "", "")
		if r.Status != StatusUnknown || r.Retryable {
			t.Fatalf("want unknown non-retryable on post-DATA EOF, got %+v", r)
		}
	})

	t.Run("timeout after DATA transmission returns unknown (C-07)", func(t *testing.T) {
		host, port, _, cleanup := startMockSMTPServer(t, mockSMTPBehavior{hangAfterData: 2 * time.Second})
		defer cleanup()

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		c := NewClient()
		r := c.TestSend(ctx, Config{
			Host: host, Port: port, TLSMode: TLSModeNone, AllowInsecurePlain: true,
			AuthMode: AuthModeNone, From: "u@example.com", To: []string{"a@example.com"},
			TimeoutSeconds: 5,
		}, Secrets{}, "console", "", "")
		if r.Status != StatusUnknown || r.Retryable || r.ErrorCode != "transport_timeout" {
			t.Fatalf("want unknown transport_timeout on post-DATA hang, got %+v", r)
		}
	})
}
