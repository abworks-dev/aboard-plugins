package channel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	StatusDelivered = "delivered"
	StatusFailed    = "failed"
	StatusRejected  = "rejected"
	StatusUnknown   = "unknown"

	FormatMarkdown = "markdown"
	FormatText     = "text"

	DefaultWebhookURL     = "https://qyapi.weixin.qq.com/cgi-bin/webhook/send"
	DefaultHost           = "qyapi.weixin.qq.com"
	DefaultTimeoutSeconds = 15
	MinTimeoutSeconds     = 1
	MaxTimeoutSeconds     = 60
	MaxResponseBytes      = 64 << 10
	MaxMarkdownBytes      = 4096
	MaxTextBytes          = 2048
)

var (
	errPrivateAddressBlocked = errors.New("target resolves to a private, loopback, or link-local address")
	webhookKeyPattern        = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
	queryKeyPattern          = regexp.MustCompile(`(?i)(key)=[^&\s"']+`)
	cgnatPrefix              = netip.MustParsePrefix("100.64.0.0/10")
	ec2MetadataIPv6          = netip.MustParseAddr("fd00:ec2::254")
)

// Config defines non-secret configuration for the WeCom (企业微信) group bot webhook channel.
type Config struct {
	WebhookURL          string `json:"webhookUrl,omitempty"`
	MsgFormat           string `json:"msgFormat,omitempty"` // "markdown" (default) | "text"
	TimeoutSeconds      int    `json:"timeoutSeconds,omitempty"`
	AllowCustomHost     bool   `json:"allowCustomHost,omitempty"`
	AllowInsecureHTTP   bool   `json:"allowInsecureHttp,omitempty"`
	AllowPrivateNetwork bool   `json:"allowPrivateNetwork,omitempty"`
}

// Secrets carries Host-resolved WeCom bot credentials (never stored in plain config).
type Secrets struct {
	WebhookKey string `json:"webhookKey,omitempty"`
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

// Receipt describes the structured delivery outcome.
type Receipt struct {
	Status          string `json:"status"`
	RemoteMessageID string `json:"remoteMessageId,omitempty"`
	Retryable       bool   `json:"retryable"`
	ErrorCode       string `json:"errorCode,omitempty"`
	ErrorMessage    string `json:"errorMessage,omitempty"`
}

// Client dispatches WeCom group bot webhook notifications.
type Client struct {
	HTTPClient *http.Client
	Now        func() time.Time
	ResolveIPs func(ctx context.Context, host string) ([]net.IPAddr, error)
}

// NewClient constructs a WeCom notification client.
func NewClient() *Client {
	return &Client{
		Now: time.Now,
	}
}

// Normalize applies defaults to a copy of Config.
func (c Config) Normalize() Config {
	out := c
	out.WebhookURL = strings.TrimSpace(out.WebhookURL)
	if out.WebhookURL == "" {
		out.WebhookURL = DefaultWebhookURL
	}
	out.MsgFormat = strings.ToLower(strings.TrimSpace(out.MsgFormat))
	if out.MsgFormat == "" {
		out.MsgFormat = FormatMarkdown
	}
	if out.TimeoutSeconds == 0 {
		out.TimeoutSeconds = DefaultTimeoutSeconds
	}
	return out
}

// Validate performs silent, side-effect-free config validation.
func Validate(raw Config) error {
	cfg := raw.Normalize()
	if cfg.MsgFormat != FormatMarkdown && cfg.MsgFormat != FormatText {
		return fmt.Errorf("unsupported msgFormat %q (allowed: markdown, text)", cfg.MsgFormat)
	}
	if raw.TimeoutSeconds < 0 || cfg.TimeoutSeconds < MinTimeoutSeconds || cfg.TimeoutSeconds > MaxTimeoutSeconds {
		return fmt.Errorf("timeoutSeconds must be between %d and %d", MinTimeoutSeconds, MaxTimeoutSeconds)
	}
	return validateWebhookURL(cfg.WebhookURL, cfg.AllowCustomHost, cfg.AllowInsecureHTTP, cfg.AllowPrivateNetwork)
}

// ValidateSecrets validates the WeCom webhookKey without echoing its value.
func ValidateSecrets(secrets Secrets, requireKey bool) error {
	key := strings.TrimSpace(secrets.WebhookKey)
	if requireKey && key == "" {
		return errors.New("webhookKey secret is required")
	}
	if key != "" {
		if key != secrets.WebhookKey || containsControlChars(key) || !webhookKeyPattern.MatchString(key) {
			return errors.New("webhookKey secret must be 16..128 alphanumeric, underscore, or hyphen characters")
		}
	}
	return nil
}

// BuildRequestURL attaches the secret key query parameter to the WeCom webhook URL.
func BuildRequestURL(baseURL, webhookKey string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", errors.New("invalid webhookUrl")
	}
	q := u.Query()
	q.Set("key", webhookKey)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// BuildMarkdown renders a WeCom markdown notification with severity badge and sanitized summary.
func BuildMarkdown(msg Message) string {
	title := sanitizeMarkdownText(strings.TrimSpace(msg.Title))
	if title == "" {
		title = "Aboard 通知"
	}

	var b strings.Builder
	b.WriteString("### ")
	b.WriteString(severityBadgeMarkdown(msg.Severity, msg.ActionRequired))
	b.WriteString(" ")
	b.WriteString(title)
	b.WriteString("\n")

	if msg.Scope == "workspace" && strings.TrimSpace(msg.WorkspaceName) != "" {
		b.WriteString("> **空间**：")
		b.WriteString(sanitizeMarkdownText(strings.TrimSpace(msg.WorkspaceName)))
		b.WriteString("\n")
	} else if msg.Scope == "console" {
		b.WriteString("> **范围**：控制台\n")
	}

	var footer strings.Builder
	if link := sanitizeDeepLink(msg.DeepLink); link != "" {
		footer.WriteString("\n[在 Aboard 中查看](")
		footer.WriteString(escapeMarkdownURL(link))
		footer.WriteString(")")
	}
	if ts := sanitizeMarkdownText(strings.TrimSpace(msg.CreatedAt)); ts != "" {
		footer.WriteString("\n> <font color=\"comment\">时间：")
		footer.WriteString(ts)
		footer.WriteString("</font>")
	}

	if summary := sanitizeMarkdownText(strings.TrimSpace(msg.Summary)); summary != "" {
		headerStr := b.String()
		footerStr := footer.String()
		budget := MaxMarkdownBytes - len(headerStr) - len(footerStr) - 2
		if budget > 0 {
			b.WriteString("\n")
			b.WriteString(truncateUTF8(summary, budget))
		}
	}
	b.WriteString(footer.String())
	return truncateUTF8(strings.TrimSpace(b.String()), MaxMarkdownBytes)
}

// BuildPlainText renders a clean plain-text WeCom notification message.
func BuildPlainText(msg Message) string {
	var b strings.Builder
	b.WriteString(severityPrefix(msg.Severity, msg.ActionRequired))
	b.WriteString(" ")
	title := strings.TrimSpace(msg.Title)
	if title == "" {
		title = "Aboard 通知"
	}
	b.WriteString(title)
	if msg.Scope == "workspace" && strings.TrimSpace(msg.WorkspaceName) != "" {
		b.WriteString("\n空间：")
		b.WriteString(strings.TrimSpace(msg.WorkspaceName))
	} else if msg.Scope == "console" {
		b.WriteString("\n范围：控制台")
	}
	if summary := strings.TrimSpace(msg.Summary); summary != "" {
		b.WriteString("\n\n")
		b.WriteString(summary)
	}
	if link := sanitizeDeepLink(msg.DeepLink); link != "" {
		b.WriteString("\n\n查看详情：")
		b.WriteString(link)
	}
	if ts := strings.TrimSpace(msg.CreatedAt); ts != "" {
		b.WriteString("\n时间：")
		b.WriteString(ts)
	}
	return truncateUTF8(b.String(), MaxTextBytes)
}

// TestSend sends a synthetic connectivity probe via WeCom group bot webhook.
func (c *Client) TestSend(ctx context.Context, cfg Config, secrets Secrets, scope, workspaceID, workspaceName string) Receipt {
	now := c.now().UTC()
	if scope == "" {
		scope = "console"
	}
	probeID := fmt.Sprintf("wecom-test-%d", now.UnixNano())
	msg := Message{
		OperationID:    probeID,
		IdempotencyKey: probeID,
		NotificationID: probeID,
		Scope:          scope,
		WorkspaceID:    workspaceID,
		WorkspaceName:  workspaceName,
		Category:       "system",
		Severity:       "info",
		Title:          "Aboard 企业微信通知连通性测试",
		Summary:        "这是一条来自 Aboard 通知中心的企业微信群机器人测试消息，用于验证 Webhook 密钥与连通性。",
		CreatedAt:      now.Format(time.RFC3339),
		RedactionLevel: "minimal",
	}
	return c.Deliver(ctx, cfg, secrets, msg)
}

// Deliver sends a notification via WeCom group bot webhook.
func (c *Client) Deliver(ctx context.Context, rawCfg Config, secrets Secrets, msg Message) Receipt {
	if err := Validate(rawCfg); err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "invalid_config",
			ErrorMessage: scrubSecrets(err.Error(), secrets.WebhookKey),
		}
	}
	if err := ValidateSecrets(secrets, true); err != nil {
		code := "invalid_credentials"
		if strings.TrimSpace(secrets.WebhookKey) == "" {
			code = "missing_credentials"
		}
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    code,
			ErrorMessage: err.Error(),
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

	cfg := rawCfg.Normalize()
	targetURL, err := BuildRequestURL(cfg.WebhookURL, secrets.WebhookKey)
	if err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "invalid_config",
			ErrorMessage: "failed to construct WeCom webhook URL",
		}
	}

	var payload map[string]any
	if cfg.MsgFormat == FormatText {
		payload = map[string]any{
			"msgtype": "text",
			"text": map[string]string{
				"content": BuildPlainText(msg),
			},
		}
	} else {
		payload = map[string]any{
			"msgtype": "markdown",
			"markdown": map[string]string{
				"content": BuildMarkdown(msg),
			},
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "marshal_failed", ErrorMessage: "failed to encode WeCom webhook body"}
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "invalid_request", ErrorMessage: "failed to create WeCom HTTP request"}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "Aboard-Notification-WeCom/1.0")

	resp, err := c.httpClient(cfg).Do(req)
	if err != nil {
		if errors.Is(err, errPrivateAddressBlocked) {
			return Receipt{
				Status:       StatusRejected,
				Retryable:    false,
				ErrorCode:    "ssrf_blocked",
				ErrorMessage: scrubSecrets(unwrapTransportError(err), secrets.WebhookKey),
			}
		}
		return classifyTransportError(err, secrets.WebhookKey)
	}
	defer resp.Body.Close()

	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if readErr != nil {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "response_read_error",
			ErrorMessage: scrubSecrets(fmt.Sprintf("WeCom webhook response interrupted after HTTP %d: %v", resp.StatusCode, readErr), secrets.WebhookKey),
		}
	}

	return parseWeComResponse(resp.StatusCode, respBody, secrets.WebhookKey)
}

func parseWeComResponse(httpStatus int, body []byte, secrets ...string) Receipt {
	if httpStatus >= 300 && httpStatus < 400 {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "redirect_blocked",
			ErrorMessage: fmt.Sprintf("WeCom webhook responded with redirect HTTP %d", httpStatus),
		}
	}
	if httpStatus >= 500 {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("upstream_%d", httpStatus),
			ErrorMessage: scrubSecrets(formatHTTPError("WeCom", httpStatus, body), secrets...),
		}
	}

	var parsed struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	hasJSON := len(bytes.TrimSpace(body)) > 0 && json.Unmarshal(body, &parsed) == nil

	if httpStatus == http.StatusTooManyRequests || (hasJSON && parsed.ErrCode == 45009) {
		return Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "rate_limited",
			ErrorMessage: scrubSecrets(formatHTTPError("WeCom rate limited", httpStatus, body), secrets...),
		}
	}
	if httpStatus >= 400 && httpStatus < 500 {
		errCode := fmt.Sprintf("http_%d", httpStatus)
		if hasJSON && parsed.ErrCode != 0 {
			errCode = fmt.Sprintf("wecom_%d", parsed.ErrCode)
		}
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    errCode,
			ErrorMessage: scrubSecrets(formatHTTPError("WeCom", httpStatus, body), secrets...),
		}
	}
	if httpStatus < 200 || httpStatus >= 300 {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("upstream_%d", httpStatus),
			ErrorMessage: scrubSecrets(formatHTTPError("WeCom", httpStatus, body), secrets...),
		}
	}

	if hasJSON && parsed.ErrCode != 0 {
		errCode := fmt.Sprintf("wecom_%d", parsed.ErrCode)
		switch parsed.ErrCode {
		case 93000, 40001, 40014:
			errCode = "invalid_webhook_key"
		}
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    errCode,
			ErrorMessage: scrubSecrets(fmt.Sprintf("WeCom rejected message (errcode=%d): %s", parsed.ErrCode, strings.TrimSpace(parsed.ErrMsg)), secrets...),
		}
	}

	return Receipt{
		Status:    StatusDelivered,
		Retryable: false,
	}
}

func validateWebhookURL(raw string, allowCustomHost, allowInsecureHTTP, allowPrivate bool) error {
	if raw == "" || containsControlChars(raw) {
		return errors.New("webhookUrl is invalid")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid webhookUrl: %w", err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && !(scheme == "http" && allowInsecureHTTP) {
		return errors.New("webhookUrl must use https scheme")
	}
	if parsed.Host == "" || parsed.Hostname() == "" {
		return errors.New("webhookUrl must include a valid host")
	}
	if parsed.User != nil {
		return errors.New("webhookUrl must not embed credentials")
	}
	if parsed.Fragment != "" {
		return errors.New("webhookUrl must not contain a URL fragment")
	}
	for k := range parsed.Query() {
		if strings.EqualFold(k, "key") {
			return errors.New("webhookUrl must not embed key query parameter; provide webhookKey via Host secrets")
		}
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if !allowCustomHost && host != DefaultHost {
		return fmt.Errorf("webhookUrl host %q is not allowed (expected %s)", parsed.Hostname(), DefaultHost)
	}
	if !allowPrivate {
		if err := rejectPrivateHost(parsed.Hostname()); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) resolveIPs(ctx context.Context, host string) ([]net.IPAddr, error) {
	if c != nil && c.ResolveIPs != nil {
		return c.ResolveIPs(ctx, host)
	}
	return net.DefaultResolver.LookupIPAddr(ctx, host)
}

func (c *Client) httpClient(cfg Config) *http.Client {
	if c != nil && c.HTTPClient != nil {
		cp := *c.HTTPClient
		cp.CheckRedirect = noRedirect
		return &cp
	}
	dialer := &net.Dialer{
		Timeout:   time.Duration(cfg.TimeoutSeconds) * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          8,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if cfg.AllowPrivateNetwork {
				return dialer.DialContext(ctx, network, addr)
			}
			return c.safeDialContext(ctx, dialer, network, addr)
		},
	}
	return &http.Client{
		Transport:     transport,
		CheckRedirect: noRedirect,
	}
}

func noRedirect(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}

func (c *Client) safeDialContext(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if err := rejectPrivateHost(host); err != nil {
		return nil, err
	}
	ips, err := c.resolveIPs(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, ipAddr := range ips {
		parsed, ok := netip.AddrFromSlice(ipAddr.IP)
		if !ok {
			continue
		}
		parsed = parsed.Unmap()
		if isBlockedIP(parsed) {
			return nil, fmt.Errorf("%w: %s", errPrivateAddressBlocked, parsed.String())
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no IP addresses resolved for %s", host)
	}
	return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
}

func rejectPrivateHost(host string) error {
	lower := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if lower == "" ||
		lower == "localhost" ||
		strings.HasSuffix(lower, ".localhost") ||
		strings.HasSuffix(lower, ".local") ||
		strings.HasSuffix(lower, ".internal") ||
		lower == "metadata.google.internal" ||
		lower == "metadata.goog" {
		return fmt.Errorf("%w: %s", errPrivateAddressBlocked, host)
	}
	if ip, err := netip.ParseAddr(lower); err == nil {
		if isBlockedIP(ip.Unmap()) {
			return fmt.Errorf("%w: %s", errPrivateAddressBlocked, host)
		}
	}
	return nil
}

func isBlockedIP(ip netip.Addr) bool {
	return !ip.IsValid() ||
		ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() ||
		cgnatPrefix.Contains(ip) ||
		ip == ec2MetadataIPv6
}

func unwrapTransportError(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return urlErr.Err.Error()
	}
	return err.Error()
}

func classifyTransportError(err error, secrets ...string) Receipt {
	if errors.Is(err, context.DeadlineExceeded) {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_timeout",
			ErrorMessage: "WeCom request timed out; remote delivery state is unknown",
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_timeout",
			ErrorMessage: "WeCom network timeout; remote delivery state is unknown",
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_eof",
			ErrorMessage: "WeCom connection closed unexpectedly; remote delivery state is unknown",
		}
	}
	return Receipt{
		Status:       StatusUnknown,
		Retryable:    false,
		ErrorCode:    "transport_error",
		ErrorMessage: scrubSecrets(fmt.Sprintf("WeCom delivery failed with ambiguous outcome: %s", unwrapTransportError(err)), secrets...),
	}
}

func scrubSecrets(msg string, secrets ...string) string {
	out := queryKeyPattern.ReplaceAllString(msg, "$1=[REDACTED]")
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		out = strings.ReplaceAll(out, secret, "[REDACTED]")
		if escaped := url.QueryEscape(secret); escaped != "" && escaped != secret {
			out = strings.ReplaceAll(out, escaped, "[REDACTED]")
		}
	}
	return out
}

func severityBadgeMarkdown(severity string, actionRequired bool) string {
	if actionRequired {
		return `<font color="warning">[待处理]</font>`
	}
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical":
		return `<font color="warning">[严重]</font>`
	case "warning":
		return `<font color="warning">[提醒]</font>`
	default:
		return `<font color="info">[通知]</font>`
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

func sanitizeMarkdownText(s string) string {
	return strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(s)
}

func sanitizeDeepLink(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || containsControlChars(trimmed) || strings.ContainsAny(trimmed, " \t") {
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

func escapeMarkdownURL(s string) string {
	return strings.NewReplacer("(", "%28", ")", "%29").Replace(s)
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut])
}

func formatHTTPError(prefix string, status int, body []byte) string {
	snippet := strings.TrimSpace(string(body))
	snippet = strings.ReplaceAll(snippet, "\r", " ")
	snippet = strings.ReplaceAll(snippet, "\n", " ")
	if len(snippet) > 200 {
		snippet = truncateUTF8(snippet, 200) + "..."
	}
	if snippet == "" {
		return fmt.Sprintf("%s returned HTTP %d", prefix, status)
	}
	return fmt.Sprintf("%s returned HTTP %d: %s", prefix, status, snippet)
}

func containsControlChars(s string) bool {
	for _, r := range s {
		if r == '\r' || r == '\n' || r == 0 || (r < 0x20 && r != '\t') || r == 0x7f {
			return true
		}
	}
	return false
}
