package channel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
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

	ParseModeHTML  = "HTML"
	ParseModePlain = "plain"

	DefaultAPIBaseURL     = "https://api.telegram.org"
	DefaultTimeoutSeconds = 15
	MinTimeoutSeconds     = 1
	MaxTimeoutSeconds     = 60
	MaxResponseBytes      = 64 << 10
	MaxMessageRunes       = 3800
)

var (
	errPrivateAddressBlocked = errors.New("target resolves to a private, loopback, or link-local address")
	chatIDPattern            = regexp.MustCompile(`^(?:@[A-Za-z][A-Za-z0-9_]{3,63}|-?[0-9]{1,20})$`)
	botTokenPattern          = regexp.MustCompile(`^[0-9]{5,16}:[A-Za-z0-9_-]{20,128}$`)
	botPathTokenPattern      = regexp.MustCompile(`bot[0-9]{4,20}:[A-Za-z0-9_-]+`)
	cgnatPrefix              = netip.MustParsePrefix("100.64.0.0/10")
	ec2MetadataIPv6          = netip.MustParseAddr("fd00:ec2::254")
)

// Config defines non-secret configuration for the Telegram Bot API channel.
type Config struct {
	ChatID                string `json:"chatId"`
	MessageThreadID       int64  `json:"messageThreadId,omitempty"`
	ParseMode             string `json:"parseMode,omitempty"` // "HTML" (default) | "plain"
	DisableWebPagePreview bool   `json:"disableWebPagePreview,omitempty"`
	DisableNotification   bool   `json:"disableNotification,omitempty"`
	APIBaseURL            string `json:"apiBaseUrl,omitempty"` // default https://api.telegram.org or self-hosted HTTPS Bot API
	TimeoutSeconds        int    `json:"timeoutSeconds,omitempty"`
	AllowInsecureHTTP     bool   `json:"allowInsecureHttp,omitempty"`
	AllowPrivateNetwork   bool   `json:"allowPrivateNetwork,omitempty"`
}

// Secrets carries Host-resolved Telegram Bot credentials (never stored in plain config).
type Secrets struct {
	BotToken string `json:"botToken,omitempty"`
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

// Client dispatches Telegram Bot API sendMessage notifications.
type Client struct {
	HTTPClient *http.Client
	Now        func() time.Time
	ResolveIPs func(ctx context.Context, host string) ([]net.IPAddr, error)
}

// NewClient constructs a Telegram notification client.
func NewClient() *Client {
	return &Client{
		Now: time.Now,
	}
}

// Normalize applies defaults to a copy of Config.
func (c Config) Normalize() Config {
	out := c
	out.ChatID = strings.TrimSpace(out.ChatID)
	out.APIBaseURL = strings.TrimRight(strings.TrimSpace(out.APIBaseURL), "/")
	if out.APIBaseURL == "" {
		out.APIBaseURL = DefaultAPIBaseURL
	}
	pm := strings.TrimSpace(out.ParseMode)
	switch strings.ToLower(pm) {
	case "", "html":
		out.ParseMode = ParseModeHTML
	case "plain":
		out.ParseMode = ParseModePlain
	default:
		out.ParseMode = pm
	}
	if out.TimeoutSeconds == 0 {
		out.TimeoutSeconds = DefaultTimeoutSeconds
	}
	return out
}

// Validate performs silent, side-effect-free config validation.
func Validate(raw Config) error {
	cfg := raw.Normalize()
	if cfg.ChatID == "" || containsControlChars(cfg.ChatID) || !chatIDPattern.MatchString(cfg.ChatID) {
		return errors.New("chatId must be a valid numeric Telegram chat ID or @username")
	}
	if cfg.MessageThreadID < 0 {
		return errors.New("messageThreadId must be a non-negative integer")
	}
	if cfg.ParseMode != ParseModeHTML && cfg.ParseMode != ParseModePlain {
		return fmt.Errorf("unsupported parseMode %q (allowed: HTML, plain)", cfg.ParseMode)
	}
	if raw.TimeoutSeconds < 0 || cfg.TimeoutSeconds < MinTimeoutSeconds || cfg.TimeoutSeconds > MaxTimeoutSeconds {
		return fmt.Errorf("timeoutSeconds must be between %d and %d", MinTimeoutSeconds, MaxTimeoutSeconds)
	}
	return validateAPIBaseURL(cfg.APIBaseURL, cfg.AllowInsecureHTTP, cfg.AllowPrivateNetwork)
}

// ValidateSecrets validates the Telegram botToken without echoing any secret value.
func ValidateSecrets(secrets Secrets, requireToken bool) error {
	token := strings.TrimSpace(secrets.BotToken)
	if requireToken && token == "" {
		return errors.New("botToken secret is required")
	}
	if token != "" {
		if token != secrets.BotToken || containsControlChars(token) || !botTokenPattern.MatchString(token) {
			return errors.New("botToken secret must match Telegram Bot API format (<bot_id>:<secret>)")
		}
	}
	return nil
}

// BuildHTML renders a safe Telegram HTML message with all dynamic fields escaped.
func BuildHTML(msg Message) string {
	title := strings.TrimSpace(msg.Title)
	if title == "" {
		title = "Aboard 通知"
	}
	var head strings.Builder
	head.WriteString("<b>")
	head.WriteString(html.EscapeString(severityPrefix(msg.Severity, msg.ActionRequired) + " " + title))
	head.WriteString("</b>")
	if msg.Scope == "workspace" && strings.TrimSpace(msg.WorkspaceName) != "" {
		head.WriteString("\n<b>空间</b>：")
		head.WriteString(html.EscapeString(strings.TrimSpace(msg.WorkspaceName)))
	} else if msg.Scope == "console" {
		head.WriteString("\n<b>范围</b>：控制台")
	}

	var tail strings.Builder
	if link := sanitizeDeepLink(msg.DeepLink); link != "" {
		tail.WriteString("\n\n<a href=\"")
		tail.WriteString(html.EscapeString(link))
		tail.WriteString("\">在 Aboard 中查看</a>")
	}
	if ts := strings.TrimSpace(msg.CreatedAt); ts != "" {
		tail.WriteString("\n<i>时间：")
		tail.WriteString(html.EscapeString(ts))
		tail.WriteString("</i>")
	}

	headStr := head.String()
	tailStr := tail.String()
	if summary := strings.TrimSpace(msg.Summary); summary != "" {
		escapedSummary := html.EscapeString(summary)
		// Reserve budget for head, tail, and blank line so HTML tags are never split.
		budget := MaxMessageRunes - utf8.RuneCountInString(headStr) - utf8.RuneCountInString(tailStr) - 2
		if budget > 0 {
			return headStr + "\n\n" + truncateRunesSafeHTML(escapedSummary, budget) + tailStr
		}
	}
	return headStr + tailStr
}

// BuildPlainText renders a clean plain-text Telegram message.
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
	return truncateRunes(b.String(), MaxMessageRunes)
}

// TestSend sends a synthetic connectivity probe via Telegram Bot API sendMessage.
func (c *Client) TestSend(ctx context.Context, cfg Config, secrets Secrets, scope, workspaceID, workspaceName string) Receipt {
	now := c.now().UTC()
	if scope == "" {
		scope = "console"
	}
	probeID := fmt.Sprintf("telegram-test-%d", now.UnixNano())
	msg := Message{
		OperationID:    probeID,
		IdempotencyKey: probeID,
		NotificationID: probeID,
		Scope:          scope,
		WorkspaceID:    workspaceID,
		WorkspaceName:  workspaceName,
		Category:       "system",
		Severity:       "info",
		Title:          "Aboard Telegram 通知连通性测试",
		Summary:        "这是一条来自 Aboard 通知中心的 Telegram Bot 测试消息，用于验证 Bot Token 与目标会话配置。",
		CreatedAt:      now.Format(time.RFC3339),
		RedactionLevel: "minimal",
	}
	return c.Deliver(ctx, cfg, secrets, msg)
}

// Deliver sends a notification via Telegram Bot API sendMessage.
func (c *Client) Deliver(ctx context.Context, rawCfg Config, secrets Secrets, msg Message) Receipt {
	if err := Validate(rawCfg); err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "invalid_config",
			ErrorMessage: scrubSecrets(err.Error(), secrets.BotToken),
		}
	}
	if err := ValidateSecrets(secrets, true); err != nil {
		code := "invalid_credentials"
		if strings.TrimSpace(secrets.BotToken) == "" {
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
	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", cfg.APIBaseURL, secrets.BotToken)

	payload := map[string]any{
		"chat_id": cfg.ChatID,
	}
	if cfg.MessageThreadID > 0 {
		payload["message_thread_id"] = cfg.MessageThreadID
	}
	if cfg.ParseMode == ParseModeHTML {
		payload["parse_mode"] = ParseModeHTML
		payload["text"] = BuildHTML(msg)
	} else {
		payload["text"] = BuildPlainText(msg)
	}
	if cfg.DisableWebPagePreview {
		payload["disable_web_page_preview"] = true
	}
	if cfg.DisableNotification {
		payload["disable_notification"] = true
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "marshal_failed", ErrorMessage: "failed to encode Telegram sendMessage body"}
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "invalid_request", ErrorMessage: "failed to create Telegram HTTP request"}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "Aboard-Notification-Telegram/1.0")

	resp, err := c.httpClient(cfg).Do(req)
	if err != nil {
		if errors.Is(err, errPrivateAddressBlocked) {
			return Receipt{
				Status:       StatusRejected,
				Retryable:    false,
				ErrorCode:    "ssrf_blocked",
				ErrorMessage: scrubSecrets(unwrapTransportError(err), secrets.BotToken),
			}
		}
		return classifyTransportError(err, secrets.BotToken)
	}
	defer resp.Body.Close()

	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if readErr != nil {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "response_read_error",
			ErrorMessage: scrubSecrets(fmt.Sprintf("Telegram response interrupted after HTTP %d: %v", resp.StatusCode, readErr), secrets.BotToken),
		}
	}

	return parseTelegramResponse(resp.StatusCode, respBody, secrets.BotToken)
}

func parseTelegramResponse(httpStatus int, body []byte, secrets ...string) Receipt {
	if httpStatus >= 300 && httpStatus < 400 {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "redirect_blocked",
			ErrorMessage: fmt.Sprintf("Telegram Bot API responded with redirect HTTP %d", httpStatus),
		}
	}
	if httpStatus >= 500 {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("upstream_%d", httpStatus),
			ErrorMessage: scrubSecrets(formatHTTPError("Telegram", httpStatus, body), secrets...),
		}
	}

	var parsed struct {
		OK          bool   `json:"ok"`
		ErrorCode   int    `json:"error_code"`
		Description string `json:"description"`
		Result      struct {
			MessageID int64 `json:"message_id"`
		} `json:"result"`
	}
	hasJSON := len(bytes.TrimSpace(body)) > 0 && json.Unmarshal(body, &parsed) == nil

	if httpStatus == http.StatusTooManyRequests || (hasJSON && parsed.ErrorCode == http.StatusTooManyRequests) {
		return Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "rate_limited",
			ErrorMessage: scrubSecrets(formatHTTPError("Telegram rate limited", httpStatus, body), secrets...),
		}
	}
	if httpStatus == http.StatusUnauthorized || (hasJSON && parsed.ErrorCode == http.StatusUnauthorized) {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "unauthorized",
			ErrorMessage: scrubSecrets(formatHTTPError("Telegram unauthorized", httpStatus, body), secrets...),
		}
	}
	if httpStatus >= 400 && httpStatus < 500 {
		errCode := fmt.Sprintf("http_%d", httpStatus)
		if hasJSON && parsed.ErrorCode != 0 {
			errCode = fmt.Sprintf("telegram_%d", parsed.ErrorCode)
		}
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    errCode,
			ErrorMessage: scrubSecrets(formatHTTPError("Telegram", httpStatus, body), secrets...),
		}
	}
	if httpStatus < 200 || httpStatus >= 300 {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("upstream_%d", httpStatus),
			ErrorMessage: scrubSecrets(formatHTTPError("Telegram", httpStatus, body), secrets...),
		}
	}

	if hasJSON && !parsed.OK {
		errCode := "telegram_rejected"
		if parsed.ErrorCode != 0 {
			errCode = fmt.Sprintf("telegram_%d", parsed.ErrorCode)
		}
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    errCode,
			ErrorMessage: scrubSecrets(fmt.Sprintf("Telegram rejected message (code=%d): %s", parsed.ErrorCode, strings.TrimSpace(parsed.Description)), secrets...),
		}
	}

	remoteID := ""
	if hasJSON && parsed.Result.MessageID != 0 {
		remoteID = strconv.FormatInt(parsed.Result.MessageID, 10)
	}
	return Receipt{
		Status:          StatusDelivered,
		RemoteMessageID: remoteID,
		Retryable:       false,
	}
}

func validateAPIBaseURL(raw string, allowInsecureHTTP, allowPrivate bool) error {
	if raw == "" || containsControlChars(raw) {
		return errors.New("apiBaseUrl is invalid")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid apiBaseUrl: %w", err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && !(scheme == "http" && allowInsecureHTTP) {
		return errors.New("apiBaseUrl must use https scheme")
	}
	if parsed.Host == "" || parsed.Hostname() == "" {
		return errors.New("apiBaseUrl must include a valid host")
	}
	if parsed.User != nil {
		return errors.New("apiBaseUrl must not embed credentials")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return errors.New("apiBaseUrl must not contain query parameters or fragments")
	}
	if botPathTokenPattern.MatchString(parsed.Path) || strings.Contains(strings.ToLower(parsed.Path), "/bot") {
		return errors.New("apiBaseUrl must not embed botToken path; provide botToken via Host secrets")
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
			ErrorMessage: "Telegram request timed out; remote delivery state is unknown",
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_timeout",
			ErrorMessage: "Telegram network timeout; remote delivery state is unknown",
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_eof",
			ErrorMessage: "Telegram connection closed unexpectedly; remote delivery state is unknown",
		}
	}
	return Receipt{
		Status:       StatusUnknown,
		Retryable:    false,
		ErrorCode:    "transport_error",
		ErrorMessage: scrubSecrets(fmt.Sprintf("Telegram delivery failed with ambiguous outcome: %s", unwrapTransportError(err)), secrets...),
	}
}

func scrubSecrets(msg string, secrets ...string) string {
	out := botPathTokenPattern.ReplaceAllString(msg, "bot[REDACTED]")
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		out = strings.ReplaceAll(out, secret, "[REDACTED]")
		if escaped := url.PathEscape(secret); escaped != "" && escaped != secret {
			out = strings.ReplaceAll(out, escaped, "[REDACTED]")
		}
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

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return strings.TrimSpace(s[:i])
		}
		count++
	}
	return s
}

func truncateRunesSafeHTML(escaped string, maxRunes int) string {
	out := truncateRunes(escaped, maxRunes)
	// Avoid ending inside a truncated HTML entity like "&amp" or "&#34".
	if amp := strings.LastIndexByte(out, '&'); amp >= 0 && amp >= len(out)-8 {
		if !strings.ContainsRune(out[amp:], ';') {
			out = strings.TrimSpace(out[:amp])
		}
	}
	return out
}

func formatHTTPError(prefix string, status int, body []byte) string {
	snippet := strings.TrimSpace(string(body))
	snippet = strings.ReplaceAll(snippet, "\r", " ")
	snippet = strings.ReplaceAll(snippet, "\n", " ")
	if len(snippet) > 200 {
		snippet = truncateRunes(snippet, 120) + "..."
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
