package channel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	StatusDelivered = "delivered"
	StatusFailed    = "failed"
	StatusRejected  = "rejected"
	StatusUnknown   = "unknown"

	DefaultAuthBaseURL    = "https://bots.qq.com"
	DefaultAPIBaseURL     = "https://api.sgroup.qq.com"
	DefaultTimeoutSeconds = 15
	MinTimeoutSeconds     = 1
	MaxTimeoutSeconds     = 60
	MaxResponseBytes      = 64 << 10
	MaxMessageRunes       = 2000

	TargetGroup   = "group"
	TargetC2C     = "c2c"
	TargetChannel = "channel"

	MsgFormatText     = "text"
	MsgFormatMarkdown = "markdown"
)

// Config defines non-secret configuration for the Tencent QQ Bot Open Platform channel.
type Config struct {
	AppID               string `json:"appId"`
	TargetType          string `json:"targetType"`
	GroupOpenID         string `json:"groupOpenId,omitempty"`
	UserOpenID          string `json:"userOpenId,omitempty"`
	ChannelID           string `json:"channelId,omitempty"`
	MsgFormat           string `json:"msgFormat,omitempty"` // "text" (0) | "markdown" (2)
	MsgID               string `json:"msgId,omitempty"`
	EventID             string `json:"eventId,omitempty"`
	AuthBaseURL         string `json:"authBaseUrl,omitempty"`
	APIBaseURL          string `json:"apiBaseUrl,omitempty"`
	TimeoutSeconds      int    `json:"timeoutSeconds,omitempty"`
	AllowInsecureHTTP   bool   `json:"allowInsecureHttp,omitempty"`
	AllowPrivateNetwork bool   `json:"allowPrivateNetwork,omitempty"`
}

// Secrets carries Host-resolved QQ Bot OAuth credentials.
type Secrets struct {
	ClientSecret string `json:"clientSecret,omitempty"`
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

type cachedToken struct {
	token     string
	expiresAt time.Time
}

// Client interacts with Tencent QQ Bot OAuth and Messaging APIs.
type Client struct {
	HTTPClient *http.Client
	Now        func() time.Time

	mu     sync.Mutex
	tokens map[string]cachedToken
}

// NewClient constructs a QQ Bot client.
func NewClient() *Client {
	return &Client{
		Now:    time.Now,
		tokens: make(map[string]cachedToken),
	}
}

// Normalize applies defaults to a copy of Config.
func (c Config) Normalize() Config {
	out := c
	out.AppID = strings.TrimSpace(out.AppID)
	out.TargetType = strings.ToLower(strings.TrimSpace(out.TargetType))
	out.GroupOpenID = strings.TrimSpace(out.GroupOpenID)
	out.UserOpenID = strings.TrimSpace(out.UserOpenID)
	out.ChannelID = strings.TrimSpace(out.ChannelID)
	out.MsgFormat = strings.ToLower(strings.TrimSpace(out.MsgFormat))
	if out.MsgFormat == "" {
		out.MsgFormat = MsgFormatText
	}
	out.MsgID = strings.TrimSpace(out.MsgID)
	out.EventID = strings.TrimSpace(out.EventID)
	out.AuthBaseURL = strings.TrimRight(strings.TrimSpace(out.AuthBaseURL), "/")
	if out.AuthBaseURL == "" {
		out.AuthBaseURL = DefaultAuthBaseURL
	}
	out.APIBaseURL = strings.TrimRight(strings.TrimSpace(out.APIBaseURL), "/")
	if out.APIBaseURL == "" {
		out.APIBaseURL = DefaultAPIBaseURL
	}
	if out.TimeoutSeconds == 0 {
		out.TimeoutSeconds = DefaultTimeoutSeconds
	}
	return out
}

// Validate performs silent, side-effect-free validation (C-05).
func Validate(raw Config) error {
	cfg := raw.Normalize()
	if cfg.AppID == "" || containsControlChars(cfg.AppID) || len(cfg.AppID) > 64 {
		return errors.New("valid appId is required")
	}
	if err := validateBaseURL("authBaseUrl", cfg.AuthBaseURL, cfg.AllowInsecureHTTP, cfg.AllowPrivateNetwork); err != nil {
		return err
	}
	if err := validateBaseURL("apiBaseUrl", cfg.APIBaseURL, cfg.AllowInsecureHTTP, cfg.AllowPrivateNetwork); err != nil {
		return err
	}
	switch cfg.TargetType {
	case TargetGroup:
		if !isSafePathSegment(cfg.GroupOpenID) {
			return errors.New("valid groupOpenId is required when targetType is 'group'")
		}
	case TargetC2C:
		if !isSafePathSegment(cfg.UserOpenID) {
			return errors.New("valid userOpenId is required when targetType is 'c2c'")
		}
	case TargetChannel:
		if !isSafePathSegment(cfg.ChannelID) {
			return errors.New("valid channelId is required when targetType is 'channel'")
		}
	default:
		return fmt.Errorf("unsupported targetType %q (allowed: group, c2c, channel)", cfg.TargetType)
	}
	if cfg.MsgFormat != MsgFormatText && cfg.MsgFormat != MsgFormatMarkdown {
		return fmt.Errorf("unsupported msgFormat %q (allowed: text, markdown)", cfg.MsgFormat)
	}
	if containsControlChars(cfg.MsgID) || len(cfg.MsgID) > 128 {
		return errors.New("invalid msgId")
	}
	if containsControlChars(cfg.EventID) || len(cfg.EventID) > 128 {
		return errors.New("invalid eventId")
	}
	if raw.TimeoutSeconds < 0 || cfg.TimeoutSeconds < MinTimeoutSeconds || cfg.TimeoutSeconds > MaxTimeoutSeconds {
		return fmt.Errorf("timeoutSeconds must be between %d and %d", MinTimeoutSeconds, MaxTimeoutSeconds)
	}
	return nil
}

// FormatContent renders text or markdown notification content within QQ Bot limits.
func FormatContent(msg Message, format string) string {
	var b strings.Builder
	badge := severityBadge(msg.Severity, msg.ActionRequired)
	title := strings.TrimSpace(msg.Title)
	if title == "" {
		title = "Aboard 通知"
	}

	if format == MsgFormatMarkdown {
		b.WriteString("### ")
		b.WriteString(badge)
		b.WriteString(" ")
		b.WriteString(title)
		if msg.Scope == "workspace" && strings.TrimSpace(msg.WorkspaceName) != "" {
			b.WriteString("\n> 工作区：")
			b.WriteString(strings.TrimSpace(msg.WorkspaceName))
		} else if msg.Scope == "console" {
			b.WriteString("\n> 范围：控制台")
		}
		if summary := strings.TrimSpace(msg.Summary); summary != "" {
			b.WriteString("\n\n")
			b.WriteString(summary)
		}
		if link := strings.TrimSpace(msg.DeepLink); link != "" {
			b.WriteString("\n\n详情链接：")
			b.WriteString(link)
		}
		if ts := strings.TrimSpace(msg.CreatedAt); ts != "" {
			b.WriteString("\n时间：")
			b.WriteString(ts)
		}
	} else {
		b.WriteString(badge)
		b.WriteString(" ")
		b.WriteString(title)
		if msg.Scope == "workspace" && strings.TrimSpace(msg.WorkspaceName) != "" {
			b.WriteString("\n工作区：")
			b.WriteString(strings.TrimSpace(msg.WorkspaceName))
		} else if msg.Scope == "console" {
			b.WriteString("\n范围：控制台")
		}
		if summary := strings.TrimSpace(msg.Summary); summary != "" {
			b.WriteString("\n\n")
			b.WriteString(summary)
		}
		if link := strings.TrimSpace(msg.DeepLink); link != "" {
			b.WriteString("\n\n查看详情：")
			b.WriteString(link)
		}
		if ts := strings.TrimSpace(msg.CreatedAt); ts != "" {
			b.WriteString("\n时间：")
			b.WriteString(ts)
		}
	}

	return truncateRunes(b.String(), MaxMessageRunes)
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	const notice = "\n...（内容已截断，请打开 Aboard 查看完整详情）"
	nr := []rune(notice)
	keep := max - len(nr)
	if keep < 1 {
		return string([]rune(s)[:max])
	}
	return string([]rune(s)[:keep]) + notice
}

// TestSend sends a synthetic connectivity probe via QQ Bot Open Platform.
func (c *Client) TestSend(ctx context.Context, cfg Config, secrets Secrets, scope, workspaceID, workspaceName string) Receipt {
	now := c.now().UTC()
	if scope == "" {
		scope = "console"
	}
	probeID := fmt.Sprintf("qqbot-test-%d", now.UnixNano())
	msg := Message{
		OperationID:    probeID,
		IdempotencyKey: probeID,
		NotificationID: probeID,
		Scope:          scope,
		WorkspaceID:    workspaceID,
		WorkspaceName:  workspaceName,
		Category:       "system",
		Severity:       "info",
		Title:          "Aboard QQ 机器人连通性测试",
		Summary:        "这是一条来自 Aboard 通知中心的 QQ Bot 测试消息，用于验证 AppID、凭证与发送目标配置。",
		CreatedAt:      now.Format(time.RFC3339),
		RedactionLevel: "minimal",
	}
	return c.Deliver(ctx, cfg, secrets, msg)
}

// Deliver fetches an OAuth access token and sends the notification to the configured QQ target.
func (c *Client) Deliver(ctx context.Context, rawCfg Config, secrets Secrets, msg Message) Receipt {
	if err := Validate(rawCfg); err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "invalid_config",
			ErrorMessage: err.Error(),
		}
	}
	secret := strings.TrimSpace(secrets.ClientSecret)
	if secret == "" || containsControlChars(secret) {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "missing_credentials",
			ErrorMessage: "clientSecret secret is required for QQ Bot OAuth",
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

	// Step 1 (pre-flight): obtain OAuth access token.
	token, tokenErrReceipt := c.getAccessToken(ctx, cfg, secret)
	if tokenErrReceipt != nil {
		return *tokenErrReceipt
	}

	// Step 2: dispatch outbound message via QQ Bot Open Platform.
	endpoint, body, err := buildMessageRequest(cfg, msg)
	if err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "marshal_failed",
			ErrorMessage: err.Error(),
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "invalid_request", ErrorMessage: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "QQBot "+token)
	req.Header.Set("User-Agent", "Aboard-Notification-QQBot/1.0")

	resp, err := c.httpClient(cfg).Do(req)
	if err != nil {
		if errors.Is(err, errPrivateAddressBlocked) {
			return Receipt{Status: StatusRejected, ErrorCode: "ssrf_blocked", ErrorMessage: err.Error()}
		}
		return classifyDeliveryTransportError(err)
	}
	defer resp.Body.Close()

	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if readErr != nil {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "response_read_error",
			ErrorMessage: fmt.Sprintf("QQ Bot response interrupted after HTTP %d: %v", resp.StatusCode, readErr),
		}
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var okResp struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(respBody, &okResp)
		return Receipt{
			Status:          StatusDelivered,
			RemoteMessageID: strings.TrimSpace(okResp.ID),
			Retryable:       false,
		}
	}

	if resp.StatusCode >= 500 {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("upstream_%d", resp.StatusCode),
			ErrorMessage: formatHTTPError("QQ Bot API", resp.StatusCode, respBody),
		}
	}

	return mapQQErrorResponse(resp.StatusCode, respBody)
}

// AuthProbeResult summarizes a non-delivering OAuth credential check.
type AuthProbeResult struct {
	Status       string // valid | invalid | expired | unknown
	AccountLabel string
	ExpiresAt    string
	ErrorCode    string
	ErrorMessage string
}

// ProbeAuth verifies QQ Bot appId + clientSecret by requesting an OAuth token without sending any message.
func (c *Client) ProbeAuth(ctx context.Context, rawCfg Config, secrets Secrets) AuthProbeResult {
	if err := Validate(rawCfg); err != nil {
		return AuthProbeResult{Status: "invalid", ErrorCode: "invalid_config", ErrorMessage: err.Error()}
	}
	secret := strings.TrimSpace(secrets.ClientSecret)
	if secret == "" || containsControlChars(secret) {
		return AuthProbeResult{Status: "invalid", ErrorCode: "missing_credentials", ErrorMessage: "clientSecret secret is required"}
	}
	cfg := rawCfg.Normalize()
	_, expiresAt, receipt := c.fetchAccessToken(ctx, cfg, secret, true)
	if receipt != nil {
		status := "invalid"
		if receipt.Status == StatusFailed || receipt.Status == StatusUnknown {
			status = "unknown"
		}
		return AuthProbeResult{
			Status:       status,
			ErrorCode:    receipt.ErrorCode,
			ErrorMessage: receipt.ErrorMessage,
		}
	}
	return AuthProbeResult{
		Status:       "valid",
		AccountLabel: "QQBot:" + cfg.AppID,
		ExpiresAt:    expiresAt.UTC().Format(time.RFC3339),
	}
}

func (c *Client) getAccessToken(ctx context.Context, cfg Config, clientSecret string) (string, *Receipt) {
	tok, _, receipt := c.fetchAccessToken(ctx, cfg, clientSecret, false)
	return tok, receipt
}

func (c *Client) fetchAccessToken(ctx context.Context, cfg Config, clientSecret string, forceRefresh bool) (string, time.Time, *Receipt) {
	cacheKey := cfg.AuthBaseURL + "|" + cfg.AppID + "|" + hashSecret(clientSecret)
	now := c.now()

	if !forceRefresh {
		c.mu.Lock()
		if c.tokens != nil {
			if entry, ok := c.tokens[cacheKey]; ok && now.Add(60*time.Second).Before(entry.expiresAt) {
				c.mu.Unlock()
				return entry.token, entry.expiresAt, nil
			}
		}
		c.mu.Unlock()
	}

	payload, _ := json.Marshal(map[string]string{
		"appId":        cfg.AppID,
		"clientSecret": clientSecret,
	})
	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	endpoint := cfg.AuthBaseURL + "/app/getAppAccessToken"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", time.Time{}, &Receipt{Status: StatusRejected, ErrorCode: "invalid_request", ErrorMessage: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "Aboard-Notification-QQBot/1.0")

	resp, err := c.httpClient(cfg).Do(req)
	if err != nil {
		if errors.Is(err, errPrivateAddressBlocked) {
			return "", time.Time{}, &Receipt{Status: StatusRejected, ErrorCode: "ssrf_blocked", ErrorMessage: err.Error()}
		}
		// Pre-flight failure BEFORE sending the message: safely retryable `failed`!
		return "", time.Time{}, &Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "oauth_transport_failed",
			ErrorMessage: fmt.Sprintf("failed to contact QQ Bot OAuth endpoint: %v", err),
		}
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if readErr != nil {
		return "", time.Time{}, &Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "oauth_read_failed",
			ErrorMessage: fmt.Sprintf("failed reading QQ Bot OAuth response: %v", readErr),
		}
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		return "", time.Time{}, &Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "rate_limited",
			ErrorMessage: "QQ Bot OAuth rate limited (HTTP 429)",
		}
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return "", time.Time{}, &Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "oauth_rejected",
			ErrorMessage: formatHTTPError("QQ Bot OAuth", resp.StatusCode, body),
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", time.Time{}, &Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    fmt.Sprintf("oauth_http_%d", resp.StatusCode),
			ErrorMessage: formatHTTPError("QQ Bot OAuth", resp.StatusCode, body),
		}
	}

	var raw struct {
		AccessToken string          `json:"access_token"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
		Code        int             `json:"code"`
		Message     string          `json:"message"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return "", time.Time{}, &Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "oauth_invalid_response",
			ErrorMessage: "QQ Bot OAuth returned invalid JSON",
		}
	}
	token := strings.TrimSpace(raw.AccessToken)
	if token == "" || containsControlChars(token) {
		return "", time.Time{}, &Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "oauth_rejected",
			ErrorMessage: fmt.Sprintf("QQ Bot OAuth did not return access_token (code=%d %s)", raw.Code, strings.TrimSpace(raw.Message)),
		}
	}

	ttlSec := parseFlexibleInt(raw.ExpiresIn)
	if ttlSec <= 0 {
		ttlSec = 3600
	}
	expiresAt := now.Add(time.Duration(ttlSec) * time.Second)

	c.mu.Lock()
	if c.tokens == nil {
		c.tokens = make(map[string]cachedToken)
	}
	c.tokens[cacheKey] = cachedToken{
		token:     token,
		expiresAt: expiresAt,
	}
	c.mu.Unlock()

	return token, expiresAt, nil
}

func buildMessageRequest(cfg Config, msg Message) (string, []byte, error) {
	content := FormatContent(msg, cfg.MsgFormat)
	payload := make(map[string]any)

	if cfg.TargetType == TargetChannel {
		endpoint := fmt.Sprintf("%s/channels/%s/messages", cfg.APIBaseURL, url.PathEscape(cfg.ChannelID))
		if cfg.MsgFormat == MsgFormatMarkdown {
			payload["markdown"] = map[string]string{"content": content}
		} else {
			payload["content"] = content
		}
		if cfg.MsgID != "" {
			payload["msg_id"] = cfg.MsgID
		}
		if cfg.EventID != "" {
			payload["event_id"] = cfg.EventID
		}
		raw, err := json.Marshal(payload)
		return endpoint, raw, err
	}

	var endpoint string
	if cfg.TargetType == TargetGroup {
		endpoint = fmt.Sprintf("%s/v2/groups/%s/messages", cfg.APIBaseURL, url.PathEscape(cfg.GroupOpenID))
	} else {
		endpoint = fmt.Sprintf("%s/v2/users/%s/messages", cfg.APIBaseURL, url.PathEscape(cfg.UserOpenID))
	}

	if cfg.MsgFormat == MsgFormatMarkdown {
		payload["msg_type"] = 2
		payload["markdown"] = map[string]string{"content": content}
	} else {
		payload["msg_type"] = 0
		payload["content"] = content
	}
	if cfg.MsgID != "" {
		payload["msg_id"] = cfg.MsgID
	}
	if cfg.EventID != "" {
		payload["event_id"] = cfg.EventID
	}
	if seq := deterministicMsgSeq(msg.IdempotencyKey, msg.OperationID); seq > 0 {
		payload["msg_seq"] = seq
	}

	raw, err := json.Marshal(payload)
	return endpoint, raw, err
}

func deterministicMsgSeq(idempotencyKey, operationID string) int {
	key := idempotencyKey
	if key == "" {
		key = operationID
	}
	if key == "" {
		return 1
	}
	sum := sha256.Sum256([]byte(key))
	val := binary.BigEndian.Uint32(sum[:4])
	return int(val%9999) + 1
}

func mapQQErrorResponse(httpStatus int, body []byte) Receipt {
	var apiErr struct {
		Code    int    `json:"code"`
		ErrCode int    `json:"err_code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &apiErr)
	code := apiErr.Code
	if code == 0 {
		code = apiErr.ErrCode
	}
	detail := strings.TrimSpace(apiErr.Message)
	if detail == "" {
		detail = formatHTTPError("QQ Bot API", httpStatus, body)
	}

	if httpStatus == http.StatusTooManyRequests || code == 304023 || code == 304024 || code == 22010 {
		return Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "rate_limited",
			ErrorMessage: fmt.Sprintf("QQ Bot rate limited (http=%d code=%d): %s", httpStatus, code, detail),
		}
	}
	if code == 22009 || code == 304045 || code == 304046 {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "quota_exceeded",
			ErrorMessage: fmt.Sprintf("QQ Bot active message quota exceeded (code=%d): %s", code, detail),
		}
	}
	if httpStatus == http.StatusUnauthorized || httpStatus == http.StatusForbidden {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "auth_failed",
			ErrorMessage: fmt.Sprintf("QQ Bot authorization failed (http=%d code=%d): %s", httpStatus, code, detail),
		}
	}
	errCode := fmt.Sprintf("http_%d", httpStatus)
	if code != 0 {
		errCode = fmt.Sprintf("qq_%d", code)
	}
	return Receipt{
		Status:       StatusRejected,
		Retryable:    false,
		ErrorCode:    errCode,
		ErrorMessage: fmt.Sprintf("QQ Bot rejected request (http=%d code=%d): %s", httpStatus, code, detail),
	}
}

func parseFlexibleInt(raw json.RawMessage) int {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0
	}
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if parsed, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return parsed
		}
	}
	return 0
}

func hashSecret(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", sum[:8])
}

func severityBadge(severity string, actionRequired bool) string {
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

func (c *Client) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now()
	}
	return time.Now()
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
			return safeDialContext(ctx, dialer, network, addr)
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

var errPrivateAddressBlocked = errors.New("target resolves to a private, loopback, or link-local address")

func safeDialContext(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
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

func validateBaseURL(field, raw string, allowInsecureHTTP, allowPrivate bool) error {
	if raw == "" || containsControlChars(raw) {
		return fmt.Errorf("%s is invalid", field)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid %s: %w", field, err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && !(scheme == "http" && allowInsecureHTTP) {
		return fmt.Errorf("%s must use https scheme", field)
	}
	if parsed.Host == "" || parsed.Hostname() == "" {
		return fmt.Errorf("%s must include a host", field)
	}
	if parsed.User != nil {
		return fmt.Errorf("%s must not embed credentials", field)
	}
	if !allowPrivate {
		lower := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
		if lower == "localhost" || strings.HasSuffix(lower, ".localhost") || strings.HasSuffix(lower, ".local") || strings.HasSuffix(lower, ".internal") {
			return fmt.Errorf("%w: %s", errPrivateAddressBlocked, parsed.Hostname())
		}
		if ip, err := netip.ParseAddr(lower); err == nil && isBlockedIP(ip.Unmap()) {
			return fmt.Errorf("%w: %s", errPrivateAddressBlocked, parsed.Hostname())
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
		ip.IsUnspecified()
}

func isSafePathSegment(v string) bool {
	if v == "" || len(v) > 128 || containsControlChars(v) {
		return false
	}
	if strings.ContainsAny(v, "/\\?# \t") || strings.Contains(v, "..") {
		return false
	}
	return true
}

func classifyDeliveryTransportError(err error) Receipt {
	if errors.Is(err, context.DeadlineExceeded) {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_timeout",
			ErrorMessage: "QQ Bot delivery timed out; remote delivery state is unknown",
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_timeout",
			ErrorMessage: "QQ Bot delivery network timeout; remote delivery state is unknown",
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_eof",
			ErrorMessage: "QQ Bot delivery connection closed unexpectedly; remote delivery state is unknown",
		}
	}
	return Receipt{
		Status:       StatusUnknown,
		Retryable:    false,
		ErrorCode:    "transport_error",
		ErrorMessage: fmt.Sprintf("QQ Bot delivery failed with ambiguous outcome: %v", err),
	}
}

func formatHTTPError(prefix string, status int, body []byte) string {
	snippet := strings.TrimSpace(string(body))
	snippet = strings.ReplaceAll(snippet, "\r", " ")
	snippet = strings.ReplaceAll(snippet, "\n", " ")
	if len(snippet) > 200 {
		snippet = snippet[:200] + "..."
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
