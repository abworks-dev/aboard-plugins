package channel

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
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

	DefaultWebhookURL     = "https://oapi.dingtalk.com/robot/send"
	DefaultHost           = "oapi.dingtalk.com"
	DefaultTimeoutSeconds = 15
	MinTimeoutSeconds     = 1
	MaxTimeoutSeconds     = 60
	MaxResponseBytes      = 64 << 10
	MaxPayloadBytes       = 18000
)

var (
	errPrivateAddressBlocked = errors.New("target resolves to a private, loopback, or link-local address")
	accessTokenPattern       = regexp.MustCompile(`^[A-Za-z0-9._-]{16,256}$`)
	querySecretPattern       = regexp.MustCompile(`(?i)(access_token|sign)=[^&\s"']+`)
	cgnatPrefix              = netip.MustParsePrefix("100.64.0.0/10")
	ec2MetadataIPv6          = netip.MustParseAddr("fd00:ec2::254")
)

// Config defines non-secret configuration for the DingTalk custom robot channel.
type Config struct {
	WebhookURL          string `json:"webhookUrl,omitempty"`
	MsgFormat           string `json:"msgFormat,omitempty"` // "markdown" (default) | "text"
	TimeoutSeconds      int    `json:"timeoutSeconds,omitempty"`
	AllowCustomHost     bool   `json:"allowCustomHost,omitempty"`
	AllowInsecureHTTP   bool   `json:"allowInsecureHttp,omitempty"`
	AllowPrivateNetwork bool   `json:"allowPrivateNetwork,omitempty"`
}

// Secrets carries Host-resolved DingTalk credentials (never stored in plain config).
type Secrets struct {
	AccessToken   string `json:"accessToken,omitempty"`
	SigningSecret string `json:"signingSecret,omitempty"` // Optional "SEC..." HMAC-SHA256 signing secret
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

// Client dispatches DingTalk custom robot webhook notifications.
type Client struct {
	HTTPClient *http.Client
	Now        func() time.Time
	ResolveIPs func(ctx context.Context, host string) ([]net.IPAddr, error)
}

// NewClient constructs a DingTalk notification client.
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

// ValidateSecrets validates DingTalk credentials without echoing any secret material.
func ValidateSecrets(secrets Secrets, requireAccessToken bool) error {
	token := strings.TrimSpace(secrets.AccessToken)
	if requireAccessToken && token == "" {
		return errors.New("accessToken secret is required")
	}
	if token != "" {
		if token != secrets.AccessToken || containsControlChars(token) || !accessTokenPattern.MatchString(token) {
			return errors.New("accessToken secret must be 16..256 safe token characters without spaces")
		}
	}
	if secrets.SigningSecret != "" {
		sec := secrets.SigningSecret
		if strings.TrimSpace(sec) != sec || containsControlChars(sec) || len(sec) < 16 || len(sec) > 256 || !strings.HasPrefix(sec, "SEC") {
			return errors.New("signingSecret must start with 'SEC' and be 16..256 non-whitespace characters")
		}
	}
	return nil
}

// ComputeSign computes DingTalk's official custom-robot HMAC-SHA256 signature:
// Base64(HMAC-SHA256(key = secret, message = "<timestampMillis>\n<secret>")).
func ComputeSign(secret string, timestampMillis int64) string {
	stringToSign := fmt.Sprintf("%d\n%s", timestampMillis, secret)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(stringToSign))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// BuildRequestURL appends access_token and optional timestamp+sign query parameters.
func BuildRequestURL(baseURL, accessToken, signingSecret string, timestampMillis int64) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", errors.New("invalid webhookUrl")
	}
	q := u.Query()
	q.Set("access_token", accessToken)
	if signingSecret != "" {
		q.Set("timestamp", strconv.FormatInt(timestampMillis, 10))
		q.Set("sign", ComputeSign(signingSecret, timestampMillis))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// BuildMarkdown renders a DingTalk markdown card title and body.
func BuildMarkdown(msg Message) (string, string) {
	rawTitle := strings.TrimSpace(msg.Title)
	if rawTitle == "" {
		rawTitle = "Aboard 通知"
	}
	prefix := severityPrefix(msg.Severity, msg.ActionRequired)
	fullTitle := prefix + " " + rawTitle

	var b strings.Builder
	b.WriteString("### ")
	b.WriteString(fullTitle)
	b.WriteString("\n\n")

	if msg.Scope == "workspace" && strings.TrimSpace(msg.WorkspaceName) != "" {
		b.WriteString("> **空间**：")
		b.WriteString(escapeMarkdownInline(strings.TrimSpace(msg.WorkspaceName)))
		b.WriteString("\n\n")
	} else if msg.Scope == "console" {
		b.WriteString("> **范围**：控制台\n\n")
	}
	if summary := strings.TrimSpace(msg.Summary); summary != "" {
		b.WriteString(summary)
		b.WriteString("\n")
	}
	if link := sanitizeDeepLink(msg.DeepLink); link != "" {
		b.WriteString("\n[在 Aboard 中查看](")
		b.WriteString(escapeMarkdownURL(link))
		b.WriteString(")\n")
	}
	if ts := strings.TrimSpace(msg.CreatedAt); ts != "" {
		b.WriteString("\n> 时间：")
		b.WriteString(ts)
	}
	return truncateUTF8(fullTitle, 256), truncateUTF8(strings.TrimSpace(b.String()), MaxPayloadBytes)
}

// BuildPlainText renders a clean plain-text DingTalk notification message.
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
	return truncateUTF8(b.String(), MaxPayloadBytes)
}

// TestSend sends a synthetic connectivity probe via DingTalk custom robot webhook.
func (c *Client) TestSend(ctx context.Context, cfg Config, secrets Secrets, scope, workspaceID, workspaceName string) Receipt {
	now := c.now().UTC()
	if scope == "" {
		scope = "console"
	}
	probeID := fmt.Sprintf("dingtalk-test-%d", now.UnixNano())
	msg := Message{
		OperationID:    probeID,
		IdempotencyKey: probeID,
		NotificationID: probeID,
		Scope:          scope,
		WorkspaceID:    workspaceID,
		WorkspaceName:  workspaceName,
		Category:       "system",
		Severity:       "info",
		Title:          "Aboard 钉钉通知连通性测试",
		Summary:        "这是一条来自 Aboard 通知中心的钉钉自定义群机器人测试消息，用于验证访问令牌与加签配置。",
		CreatedAt:      now.Format(time.RFC3339),
		RedactionLevel: "minimal",
	}
	return c.Deliver(ctx, cfg, secrets, msg)
}

// Deliver sends a notification via DingTalk custom robot webhook.
func (c *Client) Deliver(ctx context.Context, rawCfg Config, secrets Secrets, msg Message) Receipt {
	if err := Validate(rawCfg); err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "invalid_config",
			ErrorMessage: scrubSecrets(err.Error(), secrets.AccessToken, secrets.SigningSecret),
		}
	}
	if err := ValidateSecrets(secrets, true); err != nil {
		code := "invalid_credentials"
		if strings.TrimSpace(secrets.AccessToken) == "" {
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
	tsMs := c.now().UTC().UnixMilli()
	targetURL, err := BuildRequestURL(cfg.WebhookURL, secrets.AccessToken, secrets.SigningSecret, tsMs)
	if err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "invalid_config",
			ErrorMessage: "failed to construct DingTalk webhook URL",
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
		mdTitle, mdText := BuildMarkdown(msg)
		payload = map[string]any{
			"msgtype": "markdown",
			"markdown": map[string]string{
				"title": mdTitle,
				"text":  mdText,
			},
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "marshal_failed", ErrorMessage: "failed to encode DingTalk webhook body"}
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "invalid_request", ErrorMessage: "failed to create DingTalk HTTP request"}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "Aboard-Notification-DingTalk/1.0")

	resp, err := c.httpClient(cfg).Do(req)
	if err != nil {
		if errors.Is(err, errPrivateAddressBlocked) {
			return Receipt{
				Status:       StatusRejected,
				Retryable:    false,
				ErrorCode:    "ssrf_blocked",
				ErrorMessage: scrubSecrets(unwrapTransportError(err), secrets.AccessToken, secrets.SigningSecret),
			}
		}
		return classifyTransportError(err, secrets.AccessToken, secrets.SigningSecret)
	}
	defer resp.Body.Close()

	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if readErr != nil {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "response_read_error",
			ErrorMessage: scrubSecrets(fmt.Sprintf("DingTalk webhook response interrupted after HTTP %d: %v", resp.StatusCode, readErr), secrets.AccessToken, secrets.SigningSecret),
		}
	}

	return parseDingTalkResponse(resp.StatusCode, respBody, secrets.AccessToken, secrets.SigningSecret)
}

func parseDingTalkResponse(httpStatus int, body []byte, secrets ...string) Receipt {
	if httpStatus >= 300 && httpStatus < 400 {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "redirect_blocked",
			ErrorMessage: fmt.Sprintf("DingTalk webhook responded with redirect HTTP %d", httpStatus),
		}
	}
	if httpStatus >= 500 {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("upstream_%d", httpStatus),
			ErrorMessage: scrubSecrets(formatHTTPError("DingTalk", httpStatus, body), secrets...),
		}
	}

	var parsed struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	hasJSON := len(bytes.TrimSpace(body)) > 0 && json.Unmarshal(body, &parsed) == nil

	if httpStatus == http.StatusTooManyRequests || (hasJSON && parsed.ErrCode == 130101) {
		return Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "rate_limited",
			ErrorMessage: scrubSecrets(formatHTTPError("DingTalk rate limited", httpStatus, body), secrets...),
		}
	}
	if httpStatus >= 400 && httpStatus < 500 {
		errCode := fmt.Sprintf("http_%d", httpStatus)
		if hasJSON && parsed.ErrCode != 0 {
			errCode = fmt.Sprintf("dingtalk_%d", parsed.ErrCode)
		}
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    errCode,
			ErrorMessage: scrubSecrets(formatHTTPError("DingTalk", httpStatus, body), secrets...),
		}
	}
	if httpStatus < 200 || httpStatus >= 300 {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("upstream_%d", httpStatus),
			ErrorMessage: scrubSecrets(formatHTTPError("DingTalk", httpStatus, body), secrets...),
		}
	}

	if hasJSON && parsed.ErrCode != 0 {
		errCode := fmt.Sprintf("dingtalk_%d", parsed.ErrCode)
		switch parsed.ErrCode {
		case 310000:
			if strings.Contains(strings.ToLower(parsed.ErrMsg), "sign") {
				errCode = "sign_mismatch"
			}
		case 300001:
			errCode = "invalid_token"
		}
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    errCode,
			ErrorMessage: scrubSecrets(fmt.Sprintf("DingTalk rejected message (errcode=%d): %s", parsed.ErrCode, strings.TrimSpace(parsed.ErrMsg)), secrets...),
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
	q := parsed.Query()
	for k := range q {
		low := strings.ToLower(k)
		if low == "access_token" || low == "sign" || low == "timestamp" {
			return fmt.Errorf("webhookUrl must not embed %s; pass credentials via Host secrets", k)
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
			ErrorMessage: "DingTalk request timed out; remote delivery state is unknown",
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_timeout",
			ErrorMessage: "DingTalk network timeout; remote delivery state is unknown",
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_eof",
			ErrorMessage: "DingTalk connection closed unexpectedly; remote delivery state is unknown",
		}
	}
	return Receipt{
		Status:       StatusUnknown,
		Retryable:    false,
		ErrorCode:    "transport_error",
		ErrorMessage: scrubSecrets(fmt.Sprintf("DingTalk delivery failed with ambiguous outcome: %s", unwrapTransportError(err)), secrets...),
	}
}

func scrubSecrets(msg string, secrets ...string) string {
	out := querySecretPattern.ReplaceAllString(msg, "$1=[REDACTED]")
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

func escapeMarkdownInline(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `*`, `\*`, `_`, `\_`, `[`, `\[`, `]`, `\]`, "`", "\\`")
	return r.Replace(s)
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
