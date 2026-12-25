package channel

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"net/url"
	"strings"
	"time"
)

const (
	StatusDelivered = "delivered"
	StatusFailed    = "failed"
	StatusRejected  = "rejected"
	StatusUnknown   = "unknown"

	TLSModeStartTLS = "starttls"
	TLSModeImplicit = "implicit"
	TLSModeNone     = "none"

	AuthModePlain = "plain"
	AuthModeLogin = "login"
	AuthModeNone  = "none"

	DefaultPort           = 587
	DefaultTimeoutSeconds = 15
	MinTimeoutSeconds     = 1
	MaxTimeoutSeconds     = 60
	MaxRecipients         = 50
)

// Config defines non-secret configuration for the pure-Go stdlib SMTP Email channel.
type Config struct {
	Host               string   `json:"host"`
	Port               int      `json:"port,omitempty"`
	TLSMode            string   `json:"tlsMode,omitempty"`  // "starttls" (default) | "implicit" | "none"
	AuthMode           string   `json:"authMode,omitempty"` // "plain" (default) | "login" | "none"
	Username           string   `json:"username,omitempty"`
	From               string   `json:"from"`
	FromName           string   `json:"fromName,omitempty"`
	To                 []string `json:"to"`
	CC                 []string `json:"cc,omitempty"`
	SubjectPrefix      string   `json:"subjectPrefix,omitempty"`
	ServerName         string   `json:"serverName,omitempty"`
	InsecureSkipVerify bool     `json:"insecureSkipVerify,omitempty"`
	AllowInsecurePlain bool     `json:"allowInsecurePlain,omitempty"`
	TimeoutSeconds     int      `json:"timeoutSeconds,omitempty"`
}

// Secrets carries Host-resolved SMTP password (never stored in plain config).
type Secrets struct {
	Password string `json:"password,omitempty"`
}

// Message carries a Host-redacted outbound notification payload.
type Message struct {
	OperationID    string         `json:"operationId"`
	IdempotencyKey string         `json:"idempotencyKey"`
	NotificationID string         `json:"notificationId"`
	Scope          string         `json:"scope"`
	WorkspaceID    string         `json:"workspaceId,omitempty"`
	WorkspaceName  string         `json:"workspaceName,omitempty"`
	Category       string         `json:"category"`
	Severity       string         `json:"severity"`
	ActionRequired bool           `json:"actionRequired"`
	Title          string         `json:"title"`
	Summary        string         `json:"summary"`
	DeepLink       string         `json:"deepLink,omitempty"`
	CreatedAt      string         `json:"createdAt"`
	RedactionLevel string         `json:"redactionLevel,omitempty"`
	Extra          map[string]any `json:"extra,omitempty"`
}

// Receipt describes the structured SMTP delivery outcome preserving C-07 semantics.
type Receipt struct {
	Status          string `json:"status"`
	RemoteMessageID string `json:"remoteMessageId,omitempty"`
	Retryable       bool   `json:"retryable"`
	ErrorCode       string `json:"errorCode,omitempty"`
	ErrorMessage    string `json:"errorMessage,omitempty"`
}

// Client sends multipart UTF-8 notification emails using Go stdlib net/smtp + crypto/tls.
type Client struct {
	Now func() time.Time
}

// NewClient constructs an SMTP Email client.
func NewClient() *Client {
	return &Client{Now: time.Now}
}

// Normalize applies defaults to a copy of Config.
func (c Config) Normalize() Config {
	out := c
	out.Host = strings.TrimSpace(out.Host)
	if out.Port == 0 {
		out.Port = DefaultPort
	}
	out.TLSMode = strings.ToLower(strings.TrimSpace(out.TLSMode))
	if out.TLSMode == "" {
		if out.Port == 465 {
			out.TLSMode = TLSModeImplicit
		} else {
			out.TLSMode = TLSModeStartTLS
		}
	}
	if out.TLSMode == "smtps" {
		out.TLSMode = TLSModeImplicit
	}
	out.AuthMode = strings.ToLower(strings.TrimSpace(out.AuthMode))
	if out.AuthMode == "" {
		if strings.TrimSpace(out.Username) != "" {
			out.AuthMode = AuthModePlain
		} else {
			out.AuthMode = AuthModeNone
		}
	}
	out.Username = strings.TrimSpace(out.Username)
	out.From = strings.TrimSpace(out.From)
	out.FromName = strings.TrimSpace(out.FromName)
	out.SubjectPrefix = strings.TrimSpace(out.SubjectPrefix)
	if out.SubjectPrefix == "" {
		out.SubjectPrefix = "[Aboard]"
	}
	out.ServerName = strings.TrimSpace(out.ServerName)
	if out.ServerName == "" {
		out.ServerName = out.Host
	}
	if out.TimeoutSeconds == 0 {
		out.TimeoutSeconds = DefaultTimeoutSeconds
	}
	return out
}

// Validate performs silent, side-effect-free validation with strict header injection prevention (C-05).
func Validate(raw Config) error {
	cfg := raw.Normalize()
	if cfg.Host == "" || containsForbiddenHeaderChars(cfg.Host) || strings.ContainsAny(cfg.Host, " \t/") {
		return errors.New("valid SMTP host is required")
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return errors.New("SMTP port must be between 1 and 65535")
	}
	if containsForbiddenHeaderChars(cfg.ServerName) {
		return errors.New("serverName contains forbidden control or CRLF characters")
	}
	switch cfg.TLSMode {
	case TLSModeStartTLS, TLSModeImplicit:
	case TLSModeNone:
		if !cfg.AllowInsecurePlain {
			return errors.New("tlsMode 'none' requires explicit allowInsecurePlain=true")
		}
	default:
		return fmt.Errorf("unsupported tlsMode %q (allowed: starttls, implicit, none)", cfg.TLSMode)
	}

	switch cfg.AuthMode {
	case AuthModePlain, AuthModeLogin:
		if cfg.Username == "" || containsForbiddenHeaderChars(cfg.Username) {
			return errors.New("valid username is required when authMode is plain or login")
		}
	case AuthModeNone:
	default:
		return fmt.Errorf("unsupported authMode %q (allowed: plain, login, none)", cfg.AuthMode)
	}

	if err := validateEmailAddress("from", cfg.From); err != nil {
		return err
	}
	if containsForbiddenHeaderChars(cfg.FromName) || len(cfg.FromName) > 128 {
		return errors.New("fromName contains forbidden control/CRLF characters or exceeds 128 bytes")
	}
	if containsForbiddenHeaderChars(cfg.SubjectPrefix) || len(cfg.SubjectPrefix) > 64 {
		return errors.New("subjectPrefix contains forbidden control/CRLF characters or exceeds 64 bytes")
	}
	if len(cfg.To) == 0 {
		return errors.New("at least one 'to' recipient address is required")
	}
	if len(cfg.To)+len(cfg.CC) > MaxRecipients {
		return fmt.Errorf("total recipients exceed maximum %d", MaxRecipients)
	}
	for i, addr := range cfg.To {
		if err := validateEmailAddress(fmt.Sprintf("to[%d]", i), addr); err != nil {
			return err
		}
	}
	for i, addr := range cfg.CC {
		if err := validateEmailAddress(fmt.Sprintf("cc[%d]", i), addr); err != nil {
			return err
		}
	}
	if raw.TimeoutSeconds < 0 || cfg.TimeoutSeconds < MinTimeoutSeconds || cfg.TimeoutSeconds > MaxTimeoutSeconds {
		return fmt.Errorf("timeoutSeconds must be between %d and %d", MinTimeoutSeconds, MaxTimeoutSeconds)
	}
	return nil
}

// BuildMIME constructs a standards-compliant RFC 5322 multipart/alternative (text/plain + text/html) email.
func BuildMIME(cfg Config, msg Message, now time.Time) (messageID string, raw []byte, err error) {
	norm := cfg.Normalize()
	if err := Validate(norm); err != nil {
		return "", nil, err
	}

	domain := "aboard.local"
	if at := strings.LastIndex(norm.From, "@"); at > 0 && at+1 < len(norm.From) {
		domain = norm.From[at+1:]
	}
	messageID = fmt.Sprintf("<%s.%d@%s>", randomHex(8), now.UTC().UnixNano(), domain)
	boundary := "aboard-alt-" + randomHex(12)

	cleanTitle := sanitizeSingleLine(msg.Title)
	if cleanTitle == "" {
		cleanTitle = "Aboard 通知"
	}
	subject := strings.TrimSpace(norm.SubjectPrefix + " " + severityPrefix(msg.Severity, msg.ActionRequired) + " " + cleanTitle)

	fromHeader := formatFromHeader(norm.FromName, norm.From)
	toList := trimAll(norm.To)
	ccList := trimAll(norm.CC)

	plainBody := buildPlainBody(msg)
	htmlBody := buildHTMLBody(msg)

	var buf bytes.Buffer
	writeHeader := func(name, val string) {
		buf.WriteString(name)
		buf.WriteString(": ")
		buf.WriteString(val)
		buf.WriteString("\r\n")
	}

	writeHeader("From", fromHeader)
	writeHeader("To", strings.Join(toList, ", "))
	if len(ccList) > 0 {
		writeHeader("Cc", strings.Join(ccList, ", "))
	}
	writeHeader("Subject", mime.QEncoding.Encode("utf-8", subject))
	writeHeader("Date", now.UTC().Format(time.RFC1123Z))
	writeHeader("Message-ID", messageID)
	writeHeader("MIME-Version", "1.0")
	writeHeader("Auto-Submitted", "auto-generated")
	if opID := sanitizeHeaderToken(msg.OperationID); opID != "" {
		writeHeader("X-Aboard-Operation-Id", opID)
	}
	if nID := sanitizeHeaderToken(msg.NotificationID); nID != "" {
		writeHeader("X-Aboard-Notification-Id", nID)
	}
	writeHeader("Content-Type", fmt.Sprintf("multipart/alternative; boundary=%q", boundary))
	buf.WriteString("\r\n")

	// Part 1: text/plain (base64 wrapped at 76 chars per RFC 2045)
	buf.WriteString("--" + boundary + "\r\n")
	buf.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	buf.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	writeBase64Lines(&buf, []byte(plainBody))

	// Part 2: text/html (base64 wrapped at 76 chars per RFC 2045)
	buf.WriteString("--" + boundary + "\r\n")
	buf.WriteString("Content-Type: text/html; charset=utf-8\r\n")
	buf.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	writeBase64Lines(&buf, []byte(htmlBody))

	buf.WriteString("--" + boundary + "--\r\n")
	return messageID, buf.Bytes(), nil
}

// TestSend sends a synthetic connectivity probe email.
func (c *Client) TestSend(ctx context.Context, cfg Config, secrets Secrets, scope, workspaceID, workspaceName string) Receipt {
	now := c.now().UTC()
	if scope == "" {
		scope = "console"
	}
	probeID := fmt.Sprintf("email-test-%d", now.UnixNano())
	msg := Message{
		OperationID:    probeID,
		IdempotencyKey: probeID,
		NotificationID: probeID,
		Scope:          scope,
		WorkspaceID:    workspaceID,
		WorkspaceName:  workspaceName,
		Category:       "system",
		Severity:       "info",
		Title:          "Aboard 邮件通知连通性测试",
		Summary:        "这是一条来自 Aboard 通知中心的 SMTP 测试邮件，用于验证服务器、TLS、认证与收件人配置。",
		CreatedAt:      now.Format(time.RFC3339),
		RedactionLevel: "minimal",
	}
	return c.Deliver(ctx, cfg, secrets, msg)
}

// Deliver transmits the notification email over SMTP with strict timeout & C-07 unknown semantics.
func (c *Client) Deliver(ctx context.Context, rawCfg Config, secrets Secrets, msg Message) Receipt {
	if err := Validate(rawCfg); err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "invalid_config",
			ErrorMessage: err.Error(),
		}
	}
	cfg := rawCfg.Normalize()

	if cfg.AuthMode == AuthModePlain || cfg.AuthMode == AuthModeLogin {
		if secrets.Password == "" || strings.ContainsRune(secrets.Password, 0) {
			return Receipt{
				Status:       StatusRejected,
				Retryable:    false,
				ErrorCode:    "missing_credentials",
				ErrorMessage: "SMTP password secret is required when authMode is plain or login",
			}
		}
	}
	if strings.TrimSpace(msg.Title) == "" && strings.TrimSpace(msg.Summary) == "" {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "invalid_payload",
			ErrorMessage: "notification title and summary cannot both be empty",
		}
	}

	now := c.now().UTC()
	messageID, mimeData, err := BuildMIME(cfg, msg, now)
	if err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "mime_build_failed",
			ErrorMessage: err.Error(),
		}
	}

	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	dialCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	addr := net.JoinHostPort(cfg.Host, fmt.Sprintf("%d", cfg.Port))
	tlsCfg := &tls.Config{
		ServerName:         cfg.ServerName,
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: cfg.InsecureSkipVerify, //nolint:gosec // Explicit opt-in for self-signed private mail relays
	}

	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	if cfg.TLSMode == TLSModeImplicit {
		tlsDialer := &tls.Dialer{NetDialer: dialer, Config: tlsCfg}
		conn, err = tlsDialer.DialContext(dialCtx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(dialCtx, "tcp", addr)
	}
	if err != nil {
		return Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "smtp_connect_failed",
			ErrorMessage: fmt.Sprintf("failed to connect to SMTP server %s: %v", addr, err),
		}
	}
	_ = conn.SetDeadline(deadline)

	client, err := smtp.NewClient(conn, cfg.ServerName)
	if err != nil {
		_ = conn.Close()
		return classifyPreDataSMTPError("smtp_handshake_failed", err)
	}
	defer func() {
		_ = client.Close()
	}()

	if cfg.TLSMode == TLSModeStartTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return Receipt{
				Status:       StatusRejected,
				Retryable:    false,
				ErrorCode:    "starttls_unsupported",
				ErrorMessage: "SMTP server does not advertise STARTTLS capability",
			}
		}
		if err := client.StartTLS(tlsCfg); err != nil {
			return Receipt{
				Status:       StatusFailed,
				Retryable:    true,
				ErrorCode:    "starttls_failed",
				ErrorMessage: fmt.Sprintf("SMTP STARTTLS negotiation failed: %v", err),
			}
		}
	}

	if cfg.AuthMode != AuthModeNone {
		var auth smtp.Auth
		switch cfg.AuthMode {
		case AuthModePlain:
			auth = &plainAuth{
				username:      cfg.Username,
				password:      secrets.Password,
				allowInsecure: cfg.TLSMode == TLSModeNone && cfg.AllowInsecurePlain,
			}
		case AuthModeLogin:
			auth = &loginAuth{
				username:      cfg.Username,
				password:      secrets.Password,
				allowInsecure: cfg.TLSMode == TLSModeNone && cfg.AllowInsecurePlain,
			}
		}
		if err := client.Auth(auth); err != nil {
			return classifyAuthSMTPError(err)
		}
	}

	if err := client.Mail(cfg.From); err != nil {
		return classifyPreDataSMTPError("smtp_mail_from_failed", err)
	}
	allRecipients := append(trimAll(cfg.To), trimAll(cfg.CC)...)
	for _, rcpt := range allRecipients {
		if err := client.Rcpt(rcpt); err != nil {
			return classifyPreDataSMTPError("smtp_rcpt_failed", err)
		}
	}

	// Entering DATA phase: once payload bytes are sent, ambiguous failure MUST return `unknown` (C-07).
	wc, err := client.Data()
	if err != nil {
		return classifyPreDataSMTPError("smtp_data_init_failed", err)
	}
	if _, err := wc.Write(mimeData); err != nil {
		_ = wc.Close()
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "smtp_data_write_failed",
			ErrorMessage: fmt.Sprintf("SMTP DATA stream interrupted; delivery outcome is unknown: %v", err),
		}
	}
	if err := wc.Close(); err != nil {
		var tpErr *textproto.Error
		if errors.As(err, &tpErr) && tpErr.Code >= 500 && tpErr.Code < 600 {
			return Receipt{
				Status:       StatusRejected,
				Retryable:    false,
				ErrorCode:    fmt.Sprintf("smtp_%d", tpErr.Code),
				ErrorMessage: fmt.Sprintf("SMTP server rejected message (%d): %s", tpErr.Code, tpErr.Msg),
			}
		}
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    classifyPostDataCode(err),
			ErrorMessage: fmt.Sprintf("SMTP DATA finalization outcome ambiguous (C-07 unknown): %v", err),
		}
	}

	_ = client.Quit()
	return Receipt{
		Status:          StatusDelivered,
		RemoteMessageID: messageID,
		Retryable:       false,
	}
}

type plainAuth struct {
	username      string
	password      string
	allowInsecure bool
}

func (a *plainAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !a.allowInsecure {
		return "", nil, errors.New("refusing PLAIN auth over unencrypted connection")
	}
	resp := []byte("\x00" + a.username + "\x00" + a.password)
	return "PLAIN", resp, nil
}

func (a *plainAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("unexpected server challenge during PLAIN auth")
	}
	return nil, nil
}

type loginAuth struct {
	username      string
	password      string
	allowInsecure bool
	step          int
}

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !a.allowInsecure {
		return "", nil, errors.New("refusing LOGIN auth over unencrypted connection")
	}
	a.step = 0
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	prompt := strings.ToLower(strings.TrimSpace(string(fromServer)))
	if strings.Contains(prompt, "username") || a.step == 0 {
		a.step = 1
		return []byte(a.username), nil
	}
	if strings.Contains(prompt, "password") || a.step == 1 {
		a.step = 2
		return []byte(a.password), nil
	}
	return nil, fmt.Errorf("unexpected LOGIN auth challenge: %q", string(fromServer))
}

func classifyAuthSMTPError(err error) Receipt {
	var tpErr *textproto.Error
	if errors.As(err, &tpErr) {
		if tpErr.Code >= 500 {
			return Receipt{
				Status:       StatusRejected,
				Retryable:    false,
				ErrorCode:    "smtp_auth_failed",
				ErrorMessage: fmt.Sprintf("SMTP authentication rejected (%d): %s", tpErr.Code, tpErr.Msg),
			}
		}
		return Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    fmt.Sprintf("smtp_auth_%d", tpErr.Code),
			ErrorMessage: fmt.Sprintf("SMTP transient auth failure (%d): %s", tpErr.Code, tpErr.Msg),
		}
	}
	return Receipt{
		Status:       StatusRejected,
		Retryable:    false,
		ErrorCode:    "smtp_auth_failed",
		ErrorMessage: fmt.Sprintf("SMTP authentication failed: %v", err),
	}
}

func classifyPreDataSMTPError(defaultCode string, err error) Receipt {
	var tpErr *textproto.Error
	if errors.As(err, &tpErr) {
		if tpErr.Code >= 500 && tpErr.Code < 600 {
			return Receipt{
				Status:       StatusRejected,
				Retryable:    false,
				ErrorCode:    fmt.Sprintf("smtp_%d", tpErr.Code),
				ErrorMessage: fmt.Sprintf("SMTP server rejected command (%d): %s", tpErr.Code, tpErr.Msg),
			}
		}
		return Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    fmt.Sprintf("smtp_%d", tpErr.Code),
			ErrorMessage: fmt.Sprintf("SMTP transient error (%d): %s", tpErr.Code, tpErr.Msg),
		}
	}
	return Receipt{
		Status:       StatusFailed,
		Retryable:    true,
		ErrorCode:    defaultCode,
		ErrorMessage: err.Error(),
	}
}

func classifyPostDataCode(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "transport_timeout"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "transport_timeout"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "transport_eof"
	}
	return "smtp_data_unknown"
}

func validateEmailAddress(field, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%s email address is required", field)
	}
	if len(trimmed) > 254 || containsForbiddenHeaderChars(trimmed) {
		return fmt.Errorf("%s contains forbidden control/CRLF characters or exceeds 254 chars", field)
	}
	if strings.ContainsAny(trimmed, "<>\",; \t") {
		return fmt.Errorf("%s must be a bare email address (user@example.com)", field)
	}
	parsed, err := mail.ParseAddress(trimmed)
	if err != nil || parsed.Address != trimmed || !strings.Contains(parsed.Address, "@") {
		return fmt.Errorf("%s is not a valid email address: %q", field, raw)
	}
	parts := strings.Split(parsed.Address, "@")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || !strings.Contains(parts[1], ".") {
		return fmt.Errorf("%s must include a valid local-part and domain", field)
	}
	return nil
}

func formatFromHeader(fromName, fromAddr string) string {
	if fromName == "" {
		return fromAddr
	}
	encoded := mime.QEncoding.Encode("utf-8", fromName)
	return fmt.Sprintf("%s <%s>", encoded, fromAddr)
}

func buildPlainBody(msg Message) string {
	var b strings.Builder
	b.WriteString(severityPrefix(msg.Severity, msg.ActionRequired))
	b.WriteString(" ")
	title := strings.TrimSpace(msg.Title)
	if title == "" {
		title = "Aboard 通知"
	}
	b.WriteString(title)
	b.WriteString("\n")
	if msg.Scope == "workspace" && strings.TrimSpace(msg.WorkspaceName) != "" {
		b.WriteString("工作区：")
		b.WriteString(strings.TrimSpace(msg.WorkspaceName))
		b.WriteString("\n")
	} else if msg.Scope == "console" {
		b.WriteString("范围：控制台\n")
	}
	if ts := strings.TrimSpace(msg.CreatedAt); ts != "" {
		b.WriteString("时间：")
		b.WriteString(ts)
		b.WriteString("\n")
	}
	if summary := strings.TrimSpace(msg.Summary); summary != "" {
		b.WriteString("\n")
		b.WriteString(summary)
		b.WriteString("\n")
	}
	if link := sanitizeDeepLink(msg.DeepLink); link != "" {
		b.WriteString("\n查看详情：")
		b.WriteString(link)
		b.WriteString("\n")
	}
	return b.String()
}

func buildHTMLBody(msg Message) string {
	title := strings.TrimSpace(msg.Title)
	if title == "" {
		title = "Aboard 通知"
	}
	accent := "#2563eb"
	switch strings.ToLower(strings.TrimSpace(msg.Severity)) {
	case "critical":
		accent = "#dc2626"
	case "warning":
		accent = "#d97706"
	}

	var metaParts []string
	if msg.Scope == "workspace" && strings.TrimSpace(msg.WorkspaceName) != "" {
		metaParts = append(metaParts, "工作区："+html.EscapeString(strings.TrimSpace(msg.WorkspaceName)))
	} else if msg.Scope == "console" {
		metaParts = append(metaParts, "范围：控制台")
	}
	if ts := strings.TrimSpace(msg.CreatedAt); ts != "" {
		metaParts = append(metaParts, "时间："+html.EscapeString(ts))
	}

	summaryHTML := strings.ReplaceAll(html.EscapeString(strings.TrimSpace(msg.Summary)), "\n", "<br>")
	linkHTML := ""
	if link := sanitizeDeepLink(msg.DeepLink); link != "" {
		escapedLink := html.EscapeString(link)
		linkHTML = fmt.Sprintf(
			`<p style="margin:20px 0 0;"><a href="%s" style="display:inline-block;padding:10px 18px;background:%s;color:#ffffff;text-decoration:none;border-radius:6px;font-size:14px;">在 Aboard 中查看</a></p>`,
			escapedLink, accent,
		)
	}

	metaHTML := ""
	if len(metaParts) > 0 {
		metaHTML = `<p style="margin:6px 0 0;color:#64748b;font-size:13px;">` + strings.Join(metaParts, " · ") + `</p>`
	}

	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="zh-CN">
<head><meta charset="utf-8"><title>%s</title></head>
<body style="margin:0;padding:24px;background:#f8fafc;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',sans-serif;color:#0f172a;">
  <div style="max-width:600px;margin:0 auto;background:#ffffff;border:1px solid #e2e8f0;border-top:4px solid %s;border-radius:8px;padding:24px;">
    <div style="font-size:12px;font-weight:600;color:%s;letter-spacing:0.04em;">%s</div>
    <h1 style="margin:8px 0 0;font-size:18px;line-height:1.4;color:#0f172a;">%s</h1>
    %s
    <div style="margin:16px 0 0;font-size:14px;line-height:1.65;color:#334155;">%s</div>
    %s
    <hr style="margin:24px 0 12px;border:0;border-top:1px solid #e2e8f0;">
    <p style="margin:0;font-size:12px;color:#94a3b8;">此邮件由 Aboard 通知中心自动发送。</p>
  </div>
</body>
</html>`,
		html.EscapeString(title),
		accent,
		accent,
		html.EscapeString(severityPrefix(msg.Severity, msg.ActionRequired)),
		html.EscapeString(title),
		metaHTML,
		summaryHTML,
		linkHTML,
	)
}

func writeBase64Lines(buf *bytes.Buffer, data []byte) {
	encoded := base64.StdEncoding.EncodeToString(data)
	for len(encoded) > 76 {
		buf.WriteString(encoded[:76])
		buf.WriteString("\r\n")
		encoded = encoded[76:]
	}
	if len(encoded) > 0 {
		buf.WriteString(encoded)
		buf.WriteString("\r\n")
	}
}

func severityPrefix(severity string, actionRequired bool) string {
	if actionRequired {
		return "[待处理]"
	}
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical":
		return "[严重]"
	case "warning":
		return "[提醒]"
	default:
		return "[通知]"
	}
}

func sanitizeDeepLink(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || containsForbiddenHeaderChars(trimmed) {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "http", "aboard":
		return trimmed
	default:
		return ""
	}
}

func sanitizeSingleLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == 0 || r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, strings.TrimSpace(s))
}

func sanitizeHeaderToken(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == 0 || r < 0x21 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
}

func containsForbiddenHeaderChars(s string) bool {
	for _, r := range s {
		if r == '\r' || r == '\n' || r == 0 || (r < 0x20 && r != '\t') || r == 0x7f {
			return true
		}
	}
	return false
}

func trimAll(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, strings.TrimSpace(s))
	}
	return out
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (c *Client) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now()
	}
	return time.Now()
}
