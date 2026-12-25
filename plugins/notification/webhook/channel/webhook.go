package channel

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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
	"time"
)

const (
	StatusDelivered = "delivered"
	StatusFailed    = "failed"
	StatusRejected  = "rejected"
	StatusUnknown   = "unknown"

	DefaultTimeoutSeconds = 10
	MinTimeoutSeconds     = 1
	MaxTimeoutSeconds     = 60
	MaxResponseBytes      = 64 << 10
)

var reservedHeaders = map[string]bool{
	"host":              true,
	"content-length":    true,
	"transfer-encoding": true,
	"connection":        true,
	"keep-alive":        true,
	"proxy-connection":  true,
	"te":                true,
	"trailer":           true,
	"upgrade":           true,
}

// Config defines non-secret configuration for the generic JSON Webhook channel.
type Config struct {
	URL                 string            `json:"url"`
	Method              string            `json:"method,omitempty"`
	Headers             map[string]string `json:"headers,omitempty"`
	TimeoutSeconds      int               `json:"timeoutSeconds,omitempty"`
	AllowInsecureHTTP   bool              `json:"allowInsecureHttp,omitempty"`
	AllowPrivateNetwork bool              `json:"allowPrivateNetwork,omitempty"`
}

// Secrets defines Host-resolved credential material (never stored in plain config).
type Secrets struct {
	SigningSecret string `json:"signingSecret,omitempty"`
	BearerToken   string `json:"bearerToken,omitempty"`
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

// Receipt describes the structured delivery outcome preserving C-07 unknown semantics.
type Receipt struct {
	Status          string `json:"status"`
	RemoteMessageID string `json:"remoteMessageId,omitempty"`
	Retryable       bool   `json:"retryable"`
	ErrorCode       string `json:"errorCode,omitempty"`
	ErrorMessage    string `json:"errorMessage,omitempty"`
}

// Client dispatches webhook payloads with configurable clock and HTTP client.
type Client struct {
	HTTPClient *http.Client
	Now        func() time.Time
}

// NewClient constructs a Webhook Client with safe defaults.
func NewClient() *Client {
	return &Client{
		Now: time.Now,
	}
}

// Normalize applies defaults to a copy of Config.
func (c Config) Normalize() Config {
	out := c
	out.URL = strings.TrimSpace(out.URL)
	out.Method = strings.ToUpper(strings.TrimSpace(out.Method))
	if out.Method == "" {
		out.Method = http.MethodPost
	}
	if out.TimeoutSeconds == 0 {
		out.TimeoutSeconds = DefaultTimeoutSeconds
	}
	return out
}

// Validate performs silent, side-effect-free config validation (C-05).
func Validate(raw Config) error {
	cfg := raw.Normalize()
	if cfg.URL == "" {
		return errors.New("webhook url is required")
	}
	if containsControlChars(cfg.URL) {
		return errors.New("webhook url contains invalid control characters")
	}
	parsed, err := url.Parse(cfg.URL)
	if err != nil {
		return fmt.Errorf("invalid webhook url: %w", err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && !(scheme == "http" && cfg.AllowInsecureHTTP) {
		return errors.New("webhook url must use https scheme (set allowInsecureHttp only for trusted local testing)")
	}
	if parsed.Host == "" || parsed.Hostname() == "" {
		return errors.New("webhook url must include a valid host")
	}
	if parsed.User != nil {
		return errors.New("webhook url must not embed credentials; pass credentials via Host secrets")
	}
	if !cfg.AllowPrivateNetwork {
		if err := rejectPrivateHost(parsed.Hostname()); err != nil {
			return err
		}
	}

	switch cfg.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
	default:
		return fmt.Errorf("unsupported webhook method %q (allowed: POST, PUT, PATCH)", cfg.Method)
	}

	if raw.TimeoutSeconds < 0 || cfg.TimeoutSeconds < MinTimeoutSeconds || cfg.TimeoutSeconds > MaxTimeoutSeconds {
		return fmt.Errorf("timeoutSeconds must be between %d and %d", MinTimeoutSeconds, MaxTimeoutSeconds)
	}

	if len(cfg.Headers) > 32 {
		return errors.New("too many custom headers (maximum 32)")
	}
	for k, v := range cfg.Headers {
		if !isValidHeaderName(k) {
			return fmt.Errorf("invalid custom header name %q", k)
		}
		if reservedHeaders[strings.ToLower(k)] {
			return fmt.Errorf("custom header %q is reserved and cannot be overridden", k)
		}
		if containsControlChars(v) {
			return fmt.Errorf("custom header %q value contains forbidden control or CRLF characters", k)
		}
	}
	return nil
}

// ComputeSignature computes the X-Aboard-Signature-256 header value:
// sha256=<hex(HMAC-SHA256(secret, timestamp + "." + body))>.
func ComputeSignature(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// TestSend sends a synthetic test notification probe.
func (c *Client) TestSend(ctx context.Context, cfg Config, secrets Secrets, scope, workspaceID, workspaceName string) Receipt {
	now := c.now().UTC()
	if scope == "" {
		scope = "console"
	}
	probeID := fmt.Sprintf("test-%d", now.UnixNano())
	msg := Message{
		OperationID:    probeID,
		IdempotencyKey: probeID,
		NotificationID: probeID,
		Scope:          scope,
		WorkspaceID:    workspaceID,
		WorkspaceName:  workspaceName,
		Category:       "system",
		Severity:       "info",
		ActionRequired: false,
		Title:          "Aboard 通知渠道连通性测试",
		Summary:        "这是一条来自 Aboard 通知中心的 Webhook 测试消息，用于验证地址、鉴权与签名配置是否可用。",
		CreatedAt:      now.Format(time.RFC3339),
		RedactionLevel: "minimal",
	}
	return c.deliverEnvelope(ctx, cfg, secrets, "aboard.notification.test", msg)
}

// Deliver sends an idempotent outbound notification payload.
func (c *Client) Deliver(ctx context.Context, cfg Config, secrets Secrets, msg Message) Receipt {
	return c.deliverEnvelope(ctx, cfg, secrets, "aboard.notification", msg)
}

func (c *Client) deliverEnvelope(ctx context.Context, rawCfg Config, secrets Secrets, eventType string, msg Message) Receipt {
	if err := Validate(rawCfg); err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "invalid_config",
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
	now := c.now().UTC()
	timestamp := strconv.FormatInt(now.Unix(), 10)

	envelope := struct {
		Event          string         `json:"event"`
		Timestamp      string         `json:"timestamp"`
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
	}{
		Event:          eventType,
		Timestamp:      now.Format(time.RFC3339),
		OperationID:    msg.OperationID,
		IdempotencyKey: msg.IdempotencyKey,
		NotificationID: msg.NotificationID,
		Scope:          msg.Scope,
		WorkspaceID:    msg.WorkspaceID,
		WorkspaceName:  msg.WorkspaceName,
		Category:       msg.Category,
		Severity:       msg.Severity,
		ActionRequired: msg.ActionRequired,
		Title:          msg.Title,
		Summary:        msg.Summary,
		DeepLink:       msg.DeepLink,
		CreatedAt:      msg.CreatedAt,
		RedactionLevel: msg.RedactionLevel,
		Extra:          msg.Extra,
	}
	if envelope.IdempotencyKey == "" {
		envelope.IdempotencyKey = msg.OperationID
	}

	body, err := json.Marshal(envelope)
	if err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "marshal_failed",
			ErrorMessage: "failed to serialize webhook payload",
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, cfg.Method, cfg.URL, bytes.NewReader(body))
	if err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "invalid_request",
			ErrorMessage: err.Error(),
		}
	}

	hasAuthHeader := false
	for k, v := range cfg.Headers {
		if strings.EqualFold(k, "authorization") {
			hasAuthHeader = true
		}
		req.Header.Set(k, v)
	}
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	req.Header.Set("User-Agent", "Aboard-Notification-Webhook/1.0")
	if envelope.IdempotencyKey != "" {
		req.Header.Set("Idempotency-Key", sanitizeHeaderValue(envelope.IdempotencyKey))
	}
	if msg.OperationID != "" {
		req.Header.Set("X-Aboard-Operation-Id", sanitizeHeaderValue(msg.OperationID))
	}
	if msg.NotificationID != "" {
		req.Header.Set("X-Aboard-Notification-Id", sanitizeHeaderValue(msg.NotificationID))
	}
	req.Header.Set("X-Aboard-Timestamp", timestamp)

	if secrets.SigningSecret != "" {
		req.Header.Set("X-Aboard-Signature-256", ComputeSignature(secrets.SigningSecret, timestamp, body))
	}
	if secrets.BearerToken != "" && !hasAuthHeader {
		if containsControlChars(secrets.BearerToken) {
			return Receipt{
				Status:       StatusRejected,
				Retryable:    false,
				ErrorCode:    "invalid_credentials",
				ErrorMessage: "bearerToken contains forbidden control characters",
			}
		}
		req.Header.Set("Authorization", "Bearer "+secrets.BearerToken)
	}

	httpClient := c.httpClient(cfg)
	resp, err := httpClient.Do(req)
	if err != nil {
		if errors.Is(err, errPrivateAddressBlocked) {
			return Receipt{
				Status:       StatusRejected,
				Retryable:    false,
				ErrorCode:    "ssrf_blocked",
				ErrorMessage: err.Error(),
			}
		}
		return classifyTransportError(err)
	}
	defer resp.Body.Close()

	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if readErr != nil {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "response_read_error",
			ErrorMessage: fmt.Sprintf("response interrupted after HTTP %d: %v", resp.StatusCode, readErr),
		}
	}

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return Receipt{
			Status:          StatusDelivered,
			RemoteMessageID: extractRemoteID(resp.Header, respBody),
			Retryable:       false,
		}
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "redirect_blocked",
			ErrorMessage: fmt.Sprintf("webhook target responded with redirect HTTP %d", resp.StatusCode),
		}
	case resp.StatusCode == http.StatusTooManyRequests:
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "rate_limited",
			ErrorMessage: formatHTTPError(resp.StatusCode, respBody),
		}
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("http_%d", resp.StatusCode),
			ErrorMessage: formatHTTPError(resp.StatusCode, respBody),
		}
	default:
		// HTTP 5xx (or unexpected status >= 500): upstream may have processed the request (C-07 unknown).
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("upstream_%d", resp.StatusCode),
			ErrorMessage: formatHTTPError(resp.StatusCode, respBody),
		}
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

func rejectPrivateHost(host string) error {
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") || strings.HasSuffix(lower, ".local") || strings.HasSuffix(lower, ".internal") {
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
		ip.IsUnspecified()
}

func classifyTransportError(err error) Receipt {
	if errors.Is(err, context.DeadlineExceeded) {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_timeout",
			ErrorMessage: "webhook request timed out; remote delivery state is unknown",
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_timeout",
			ErrorMessage: "webhook network timeout; remote delivery state is unknown",
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_eof",
			ErrorMessage: "webhook connection closed unexpectedly (EOF); remote delivery state is unknown",
		}
	}
	return Receipt{
		Status:       StatusUnknown,
		Retryable:    false,
		ErrorCode:    "transport_error",
		ErrorMessage: fmt.Sprintf("webhook transport failed with ambiguous outcome: %v", err),
	}
}

func extractRemoteID(headers http.Header, body []byte) string {
	for _, h := range []string{"X-Request-Id", "X-Message-Id", "X-Correlation-Id"} {
		if v := strings.TrimSpace(headers.Get(h)); v != "" && len(v) <= 128 {
			return v
		}
	}
	var obj map[string]any
	if len(body) > 0 && json.Unmarshal(body, &obj) == nil {
		for _, k := range []string{"messageId", "message_id", "id", "requestId", "request_id"} {
			if raw, ok := obj[k]; ok {
				if s, ok := raw.(string); ok {
					s = strings.TrimSpace(s)
					if s != "" && len(s) <= 128 {
						return s
					}
				}
			}
		}
	}
	return ""
}

func formatHTTPError(status int, body []byte) string {
	snippet := strings.TrimSpace(string(body))
	snippet = strings.ReplaceAll(snippet, "\r", " ")
	snippet = strings.ReplaceAll(snippet, "\n", " ")
	if len(snippet) > 200 {
		snippet = snippet[:200] + "..."
	}
	if snippet == "" {
		return fmt.Sprintf("webhook returned HTTP %d", status)
	}
	return fmt.Sprintf("webhook returned HTTP %d: %s", status, snippet)
}

func containsControlChars(s string) bool {
	for _, r := range s {
		if r == '\r' || r == '\n' || r == 0 || (r < 0x20 && r != '\t') || r == 0x7f {
			return true
		}
	}
	return false
}

func sanitizeHeaderValue(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == 0 || r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
}

func isValidHeaderName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return true
}
