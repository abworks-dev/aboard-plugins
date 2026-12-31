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

	LevelAuto          = "auto"
	LevelActive        = "active"
	LevelTimeSensitive = "timeSensitive"
	LevelPassive       = "passive"
	LevelCritical      = "critical"

	DefaultServerURL      = "https://api.day.app"
	DefaultGroup          = "Aboard"
	DefaultTimeoutSeconds = 15
	MinTimeoutSeconds     = 1
	MaxTimeoutSeconds     = 60
	MaxResponseBytes      = 64 << 10
	MaxTitleRunes         = 160
	MaxBodyRunes          = 2000
)

var (
	errPrivateAddressBlocked = errors.New("target resolves to a private, loopback, or link-local address")
	deviceKeyPattern         = regexp.MustCompile(`^[A-Za-z0-9_-]{12,128}$`)
	soundPattern             = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	cgnatPrefix              = netip.MustParsePrefix("100.64.0.0/10")
	zeroNetworkPrefix        = netip.MustParsePrefix("0.0.0.0/8")
	broadcastIPv4            = netip.MustParseAddr("255.255.255.255")
	ec2MetadataIPv6          = netip.MustParseAddr("fd00:ec2::254")
)

// Config defines non-secret configuration for the Bark iOS push notification channel.
type Config struct {
	ServerURL           string `json:"serverUrl,omitempty"` // default https://api.day.app or self-hosted HTTPS Bark server
	Group               string `json:"group,omitempty"`
	Sound               string `json:"sound,omitempty"`
	Level               string `json:"level,omitempty"` // "auto" (default) | "active" | "timeSensitive" | "passive" | "critical"
	Icon                string `json:"icon,omitempty"`
	IsArchive           bool   `json:"isArchive,omitempty"`
	TimeoutSeconds      int    `json:"timeoutSeconds,omitempty"`
	AllowInsecureHTTP   bool   `json:"allowInsecureHttp,omitempty"`
	AllowPrivateNetwork bool   `json:"allowPrivateNetwork,omitempty"`
}

// Secrets carries Host-resolved Bark credentials (never stored in plain config).
type Secrets struct {
	DeviceKey string `json:"deviceKey,omitempty"`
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

// Client dispatches Bark iOS push notifications.
type Client struct {
	HTTPClient *http.Client
	Now        func() time.Time
	ResolveIPs func(ctx context.Context, host string) ([]net.IPAddr, error)
}

// NewClient constructs a Bark notification client.
func NewClient() *Client {
	return &Client{
		Now: time.Now,
	}
}

// Normalize applies defaults to a copy of Config.
func (c Config) Normalize() Config {
	out := c
	out.ServerURL = strings.TrimRight(strings.TrimSpace(out.ServerURL), "/")
	if out.ServerURL == "" {
		out.ServerURL = DefaultServerURL
	}
	out.Group = strings.TrimSpace(out.Group)
	if out.Group == "" {
		out.Group = DefaultGroup
	}
	out.Sound = strings.TrimSpace(out.Sound)
	out.Icon = strings.TrimSpace(out.Icon)
	out.Level = normalizeLevel(out.Level)
	if out.TimeoutSeconds == 0 {
		out.TimeoutSeconds = DefaultTimeoutSeconds
	}
	return out
}

func normalizeLevel(raw string) string {
	trimmed := strings.TrimSpace(raw)
	switch strings.ToLower(trimmed) {
	case "", "auto":
		return LevelAuto
	case "active":
		return LevelActive
	case "timesensitive":
		return LevelTimeSensitive
	case "passive":
		return LevelPassive
	case "critical":
		return LevelCritical
	default:
		return trimmed
	}
}

// Validate performs silent, side-effect-free config validation.
func Validate(raw Config) error {
	cfg := raw.Normalize()
	if err := validateURL("serverUrl", cfg.ServerURL, cfg.AllowInsecureHTTP, cfg.AllowPrivateNetwork, true); err != nil {
		return err
	}
	if containsControlChars(cfg.Group) || utf8.RuneCountInString(cfg.Group) > 64 {
		return errors.New("group must be 1..64 printable characters")
	}
	if cfg.Sound != "" && (containsControlChars(cfg.Sound) || !soundPattern.MatchString(cfg.Sound)) {
		return errors.New("sound must contain only alphanumeric, dot, underscore, or hyphen characters (max 64)")
	}
	switch cfg.Level {
	case LevelAuto, LevelActive, LevelTimeSensitive, LevelPassive, LevelCritical:
	default:
		return fmt.Errorf("unsupported level %q (allowed: auto, active, timeSensitive, passive, critical)", cfg.Level)
	}
	if cfg.Icon != "" {
		if err := validateURL("icon", cfg.Icon, false, cfg.AllowPrivateNetwork, false); err != nil {
			return err
		}
	}
	if raw.TimeoutSeconds < 0 || cfg.TimeoutSeconds < MinTimeoutSeconds || cfg.TimeoutSeconds > MaxTimeoutSeconds {
		return fmt.Errorf("timeoutSeconds must be between %d and %d", MinTimeoutSeconds, MaxTimeoutSeconds)
	}
	return nil
}

// ValidateSecrets validates the Bark deviceKey without echoing its value.
func ValidateSecrets(secrets Secrets, requireKey bool) error {
	key := strings.TrimSpace(secrets.DeviceKey)
	if requireKey && key == "" {
		return errors.New("deviceKey secret is required")
	}
	if key != "" {
		if key != secrets.DeviceKey || containsControlChars(key) || !deviceKeyPattern.MatchString(key) {
			return errors.New("deviceKey secret must be 12..128 alphanumeric, underscore, or hyphen characters")
		}
	}
	return nil
}

// ResolveLevel maps Aboard notification severity to Bark push interruption level.
// When configuredLevel is "auto" or empty:
//   - critical -> "timeSensitive"
//   - warning (or actionRequired) -> "active"
//   - info -> "passive"
func ResolveLevel(configuredLevel, severity string, actionRequired bool) string {
	norm := normalizeLevel(configuredLevel)
	if norm != LevelAuto {
		return norm
	}
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical":
		return LevelTimeSensitive
	case "warning":
		return LevelActive
	case "info":
		if actionRequired {
			return LevelActive
		}
		return LevelPassive
	default:
		return LevelActive
	}
}

// BuildPayload constructs the Bark push JSON payload.
func BuildPayload(cfg Config, msg Message) map[string]any {
	norm := cfg.Normalize()
	title := strings.TrimSpace(msg.Title)
	if title == "" {
		title = "Aboard 通知"
	}
	fullTitle := truncateRunes(severityPrefix(msg.Severity, msg.ActionRequired)+" "+title, MaxTitleRunes)

	var body strings.Builder
	if msg.Scope == "workspace" && strings.TrimSpace(msg.WorkspaceName) != "" {
		body.WriteString("空间：")
		body.WriteString(strings.TrimSpace(msg.WorkspaceName))
	} else if msg.Scope == "console" {
		body.WriteString("范围：控制台")
	}
	if summary := strings.TrimSpace(msg.Summary); summary != "" {
		if body.Len() > 0 {
			body.WriteString("\n")
		}
		body.WriteString(summary)
	}
	if ts := strings.TrimSpace(msg.CreatedAt); ts != "" {
		if body.Len() > 0 {
			body.WriteString("\n")
		}
		body.WriteString("时间：")
		body.WriteString(ts)
	}
	bodyStr := truncateRunes(body.String(), MaxBodyRunes)
	if bodyStr == "" {
		bodyStr = fullTitle
	}

	payload := map[string]any{
		"title": fullTitle,
		"body":  bodyStr,
		"group": norm.Group,
		"level": ResolveLevel(norm.Level, msg.Severity, msg.ActionRequired),
	}
	if norm.Sound != "" {
		payload["sound"] = norm.Sound
	}
	if norm.Icon != "" {
		payload["icon"] = norm.Icon
	}
	if norm.IsArchive {
		payload["isArchive"] = "1"
	}
	if link := sanitizeDeepLink(msg.DeepLink); link != "" {
		payload["url"] = link
	}
	return payload
}

// TestSend sends a synthetic connectivity probe via Bark iOS push.
func (c *Client) TestSend(ctx context.Context, cfg Config, secrets Secrets, scope, workspaceID, workspaceName string) Receipt {
	now := c.now().UTC()
	if scope == "" {
		scope = "console"
	}
	probeID := fmt.Sprintf("bark-test-%d", now.UnixNano())
	msg := Message{
		OperationID:    probeID,
		IdempotencyKey: probeID,
		NotificationID: probeID,
		Scope:          scope,
		WorkspaceID:    workspaceID,
		WorkspaceName:  workspaceName,
		Category:       "system",
		Severity:       "info",
		Title:          "Aboard Bark 通知连通性测试",
		Summary:        "这是一条来自 Aboard 通知中心的 Bark 推送测试消息，用于验证设备密钥与推送服务器配置。",
		CreatedAt:      now.Format(time.RFC3339),
		RedactionLevel: "minimal",
	}
	return c.Deliver(ctx, cfg, secrets, msg)
}

// Deliver sends a notification via Bark push server.
func (c *Client) Deliver(ctx context.Context, rawCfg Config, secrets Secrets, msg Message) Receipt {
	if err := Validate(rawCfg); err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "invalid_config",
			ErrorMessage: scrubSecrets(err.Error(), secrets.DeviceKey),
		}
	}
	if err := ValidateSecrets(secrets, true); err != nil {
		code := "invalid_credentials"
		if strings.TrimSpace(secrets.DeviceKey) == "" {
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
	endpoint := fmt.Sprintf("%s/%s", cfg.ServerURL, url.PathEscape(secrets.DeviceKey))
	payload := BuildPayload(cfg, msg)

	body, err := json.Marshal(payload)
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "marshal_failed", ErrorMessage: "failed to encode Bark push body"}
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "invalid_request", ErrorMessage: "failed to create Bark HTTP request"}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "Aboard-Notification-Bark/1.0")

	resp, err := c.httpClient(cfg).Do(req)
	if err != nil {
		if errors.Is(err, errPrivateAddressBlocked) {
			return Receipt{
				Status:       StatusRejected,
				Retryable:    false,
				ErrorCode:    "ssrf_blocked",
				ErrorMessage: scrubSecrets(unwrapTransportError(err), secrets.DeviceKey),
			}
		}
		return classifyTransportError(err, secrets.DeviceKey)
	}
	defer resp.Body.Close()

	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if readErr != nil {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "response_read_error",
			ErrorMessage: scrubSecrets(fmt.Sprintf("Bark response interrupted after HTTP %d: %v", resp.StatusCode, readErr), secrets.DeviceKey),
		}
	}

	return parseBarkResponse(resp.StatusCode, respBody, secrets.DeviceKey)
}

func parseBarkResponse(httpStatus int, body []byte, secrets ...string) Receipt {
	if httpStatus >= 300 && httpStatus < 400 {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "redirect_blocked",
			ErrorMessage: fmt.Sprintf("Bark server responded with redirect HTTP %d", httpStatus),
		}
	}
	if httpStatus >= 500 {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("upstream_%d", httpStatus),
			ErrorMessage: scrubSecrets(formatHTTPError("Bark", httpStatus, body), secrets...),
		}
	}

	var parsed struct {
		Code      int    `json:"code"`
		Message   string `json:"message"`
		Timestamp int64  `json:"timestamp"`
	}
	hasJSON := len(bytes.TrimSpace(body)) > 0 && json.Unmarshal(body, &parsed) == nil

	if httpStatus == http.StatusTooManyRequests || (hasJSON && parsed.Code == http.StatusTooManyRequests) {
		return Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "rate_limited",
			ErrorMessage: scrubSecrets(formatHTTPError("Bark rate limited", httpStatus, body), secrets...),
		}
	}
	if httpStatus >= 400 && httpStatus < 500 {
		errCode := fmt.Sprintf("http_%d", httpStatus)
		if hasJSON && parsed.Code != 0 {
			errCode = fmt.Sprintf("bark_%d", parsed.Code)
		}
		low := strings.ToLower(parsed.Message)
		if strings.Contains(low, "device token") || strings.Contains(low, "device key") || strings.Contains(low, "cannot find") {
			errCode = "invalid_device_key"
		}
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    errCode,
			ErrorMessage: scrubSecrets(formatHTTPError("Bark", httpStatus, body), secrets...),
		}
	}
	if httpStatus < 200 || httpStatus >= 300 {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("upstream_%d", httpStatus),
			ErrorMessage: scrubSecrets(formatHTTPError("Bark", httpStatus, body), secrets...),
		}
	}

	if hasJSON && parsed.Code != 0 && parsed.Code != http.StatusOK {
		if parsed.Code >= 500 {
			return Receipt{
				Status:       StatusUnknown,
				Retryable:    false,
				ErrorCode:    fmt.Sprintf("upstream_%d", parsed.Code),
				ErrorMessage: scrubSecrets(fmt.Sprintf("Bark server error (code=%d): %s", parsed.Code, strings.TrimSpace(parsed.Message)), secrets...),
			}
		}
		errCode := fmt.Sprintf("bark_%d", parsed.Code)
		low := strings.ToLower(parsed.Message)
		if strings.Contains(low, "device token") || strings.Contains(low, "device key") || strings.Contains(low, "cannot find") {
			errCode = "invalid_device_key"
		}
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    errCode,
			ErrorMessage: scrubSecrets(fmt.Sprintf("Bark rejected push (code=%d): %s", parsed.Code, strings.TrimSpace(parsed.Message)), secrets...),
		}
	}

	return Receipt{
		Status:    StatusDelivered,
		Retryable: false,
	}
}

func validateURL(field, raw string, allowInsecureHTTP, allowPrivate, forbidQuery bool) error {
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
		return fmt.Errorf("%s must include a valid host", field)
	}
	if parsed.User != nil {
		return fmt.Errorf("%s must not embed credentials", field)
	}
	if parsed.Fragment != "" {
		return fmt.Errorf("%s must not contain a URL fragment", field)
	}
	if forbidQuery && parsed.RawQuery != "" {
		return fmt.Errorf("%s must not contain query parameters", field)
	}
	if field == "serverUrl" {
		host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
		if (host == "api.day.app" || strings.HasSuffix(host, ".day.app")) && strings.Trim(parsed.Path, "/") != "" {
			return errors.New("serverUrl on api.day.app must not include a path segment or embedded deviceKey; provide deviceKey via Host secrets")
		}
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
		zeroNetworkPrefix.Contains(ip) ||
		ip == broadcastIPv4 ||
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
			ErrorMessage: "Bark request timed out; remote delivery state is unknown",
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_timeout",
			ErrorMessage: "Bark network timeout; remote delivery state is unknown",
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_eof",
			ErrorMessage: "Bark connection closed unexpectedly; remote delivery state is unknown",
		}
	}
	return Receipt{
		Status:       StatusUnknown,
		Retryable:    false,
		ErrorCode:    "transport_error",
		ErrorMessage: scrubSecrets(fmt.Sprintf("Bark delivery failed with ambiguous outcome: %s", unwrapTransportError(err)), secrets...),
	}
}

func scrubSecrets(msg string, secrets ...string) string {
	out := msg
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
