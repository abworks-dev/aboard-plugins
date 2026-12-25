package channel

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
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
	"sync"
	"time"
)

const (
	StatusDelivered = "delivered"
	StatusFailed    = "failed"
	StatusRejected  = "rejected"
	StatusUnknown   = "unknown"

	ModeWebhook = "webhook"
	ModeApp     = "app"

	FormatInteractive = "interactive"
	FormatText        = "text"

	DefaultAPIBaseURL     = "https://open.feishu.cn"
	DefaultTimeoutSeconds = 15
	MinTimeoutSeconds     = 1
	MaxTimeoutSeconds     = 60
	MaxResponseBytes      = 64 << 10
)

var allowedReceiveIDTypes = map[string]bool{
	"open_id":  true,
	"user_id":  true,
	"union_id": true,
	"email":    true,
	"chat_id":  true,
}

// Config defines non-secret configuration for the Feishu (Lark) notification channel.
type Config struct {
	Mode                string `json:"mode,omitempty"` // "webhook" (default) | "app"
	WebhookURL          string `json:"webhookUrl,omitempty"`
	AppID               string `json:"appId,omitempty"`
	ReceiveIDType       string `json:"receiveIdType,omitempty"` // open_id | user_id | union_id | email | chat_id
	ReceiveID           string `json:"receiveId,omitempty"`
	APIBaseURL          string `json:"apiBaseUrl,omitempty"` // default https://open.feishu.cn (or https://open.larksuite.com)
	MsgFormat           string `json:"msgFormat,omitempty"`  // "interactive" (default) | "text"
	TimeoutSeconds      int    `json:"timeoutSeconds,omitempty"`
	AllowInsecureHTTP   bool   `json:"allowInsecureHttp,omitempty"`
	AllowPrivateNetwork bool   `json:"allowPrivateNetwork,omitempty"`
}

// Secrets carries Host-resolved Feishu credentials (never stored in plain config).
type Secrets struct {
	SigningSecret string `json:"signingSecret,omitempty"` // Optional webhook signature secret
	AppSecret     string `json:"appSecret,omitempty"`     // Required for app mode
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

type cachedTenantToken struct {
	token     string
	expiresAt time.Time
}

// Client dispatches Feishu / Lark notifications in webhook or Open Platform app mode.
type Client struct {
	HTTPClient *http.Client
	Now        func() time.Time

	mu     sync.Mutex
	tokens map[string]cachedTenantToken
}

// NewClient constructs a Feishu notification client.
func NewClient() *Client {
	return &Client{
		Now:    time.Now,
		tokens: make(map[string]cachedTenantToken),
	}
}

// Normalize applies defaults to a copy of Config.
func (c Config) Normalize() Config {
	out := c
	out.Mode = strings.ToLower(strings.TrimSpace(out.Mode))
	if out.Mode == "" {
		out.Mode = ModeWebhook
	}
	out.WebhookURL = strings.TrimSpace(out.WebhookURL)
	out.AppID = strings.TrimSpace(out.AppID)
	out.ReceiveIDType = strings.ToLower(strings.TrimSpace(out.ReceiveIDType))
	out.ReceiveID = strings.TrimSpace(out.ReceiveID)
	out.APIBaseURL = strings.TrimRight(strings.TrimSpace(out.APIBaseURL), "/")
	if out.APIBaseURL == "" {
		out.APIBaseURL = DefaultAPIBaseURL
	}
	out.MsgFormat = strings.ToLower(strings.TrimSpace(out.MsgFormat))
	if out.MsgFormat == "" {
		out.MsgFormat = FormatInteractive
	}
	if out.TimeoutSeconds == 0 {
		out.TimeoutSeconds = DefaultTimeoutSeconds
	}
	return out
}

// Validate performs silent, side-effect-free config validation (C-05).
func Validate(raw Config) error {
	cfg := raw.Normalize()
	if cfg.MsgFormat != FormatInteractive && cfg.MsgFormat != FormatText {
		return fmt.Errorf("unsupported msgFormat %q (allowed: interactive, text)", cfg.MsgFormat)
	}
	if raw.TimeoutSeconds < 0 || cfg.TimeoutSeconds < MinTimeoutSeconds || cfg.TimeoutSeconds > MaxTimeoutSeconds {
		return fmt.Errorf("timeoutSeconds must be between %d and %d", MinTimeoutSeconds, MaxTimeoutSeconds)
	}

	switch cfg.Mode {
	case ModeWebhook:
		if cfg.WebhookURL == "" {
			return errors.New("webhookUrl is required when mode is 'webhook'")
		}
		if err := validateURL("webhookUrl", cfg.WebhookURL, cfg.AllowInsecureHTTP, cfg.AllowPrivateNetwork); err != nil {
			return err
		}
	case ModeApp:
		if cfg.AppID == "" || containsControlChars(cfg.AppID) || len(cfg.AppID) > 128 {
			return errors.New("valid appId is required when mode is 'app'")
		}
		if !allowedReceiveIDTypes[cfg.ReceiveIDType] {
			return fmt.Errorf("unsupported receiveIdType %q (allowed: open_id, user_id, union_id, email, chat_id)", cfg.ReceiveIDType)
		}
		if cfg.ReceiveID == "" || containsControlChars(cfg.ReceiveID) || len(cfg.ReceiveID) > 256 {
			return errors.New("valid receiveId is required when mode is 'app'")
		}
		if err := validateURL("apiBaseUrl", cfg.APIBaseURL, cfg.AllowInsecureHTTP, cfg.AllowPrivateNetwork); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported mode %q (allowed: webhook, app)", cfg.Mode)
	}
	return nil
}

// ComputeWebhookSign computes Feishu's official custom-bot HMAC-SHA256 signature:
// Base64(HMAC-SHA256(key = "<timestamp>\n<secret>", message = "")).
func ComputeWebhookSign(secret string, timestamp int64) string {
	stringToSign := fmt.Sprintf("%d\n%s", timestamp, secret)
	mac := hmac.New(sha256.New, []byte(stringToSign))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// BuildInteractiveCard constructs a Feishu interactive card object.
func BuildInteractiveCard(msg Message) map[string]any {
	title := strings.TrimSpace(msg.Title)
	if title == "" {
		title = "Aboard 通知"
	}
	template := cardHeaderTemplate(msg.Severity, msg.ActionRequired)

	var md strings.Builder
	if msg.Scope == "workspace" && strings.TrimSpace(msg.WorkspaceName) != "" {
		md.WriteString("**工作区**：")
		md.WriteString(strings.TrimSpace(msg.WorkspaceName))
		md.WriteString("\n")
	} else if msg.Scope == "console" {
		md.WriteString("**范围**：控制台\n")
	}
	if summary := strings.TrimSpace(msg.Summary); summary != "" {
		md.WriteString(summary)
	}
	if ts := strings.TrimSpace(msg.CreatedAt); ts != "" {
		md.WriteString("\n\n**时间**：")
		md.WriteString(ts)
	}

	elements := []any{
		map[string]any{
			"tag": "div",
			"text": map[string]any{
				"tag":     "lark_md",
				"content": md.String(),
			},
		},
	}

	if link := sanitizeDeepLink(msg.DeepLink); link != "" {
		elements = append(elements, map[string]any{
			"tag": "action",
			"actions": []any{
				map[string]any{
					"tag": "button",
					"text": map[string]any{
						"tag":     "plain_text",
						"content": "在 Aboard 中查看",
					},
					"type": "primary",
					"url":  link,
				},
			},
		})
	}

	return map[string]any{
		"config": map[string]any{
			"wide_screen_mode": true,
		},
		"header": map[string]any{
			"template": template,
			"title": map[string]any{
				"tag":     "plain_text",
				"content": severityPrefix(msg.Severity, msg.ActionRequired) + " " + title,
			},
		},
		"elements": elements,
	}
}

// BuildPlainText renders a clean plain-text Feishu notification message.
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
		b.WriteString("\n工作区：")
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
	return b.String()
}

// TestSend sends a synthetic connectivity probe via Feishu.
func (c *Client) TestSend(ctx context.Context, cfg Config, secrets Secrets, scope, workspaceID, workspaceName string) Receipt {
	now := c.now().UTC()
	if scope == "" {
		scope = "console"
	}
	probeID := fmt.Sprintf("feishu-test-%d", now.UnixNano())
	msg := Message{
		OperationID:    probeID,
		IdempotencyKey: probeID,
		NotificationID: probeID,
		Scope:          scope,
		WorkspaceID:    workspaceID,
		WorkspaceName:  workspaceName,
		Category:       "system",
		Severity:       "info",
		Title:          "Aboard 飞书通知连通性测试",
		Summary:        "这是一条来自 Aboard 通知中心的飞书渠道测试消息，用于验证 Webhook 或应用机器人配置。",
		CreatedAt:      now.Format(time.RFC3339),
		RedactionLevel: "minimal",
	}
	return c.Deliver(ctx, cfg, secrets, msg)
}

// Deliver sends a notification using either Feishu Custom Bot Webhook or Open Platform App mode.
func (c *Client) Deliver(ctx context.Context, rawCfg Config, secrets Secrets, msg Message) Receipt {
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
	if cfg.Mode == ModeApp {
		return c.deliverApp(ctx, cfg, secrets, msg)
	}
	return c.deliverWebhook(ctx, cfg, secrets, msg)
}

func (c *Client) deliverWebhook(ctx context.Context, cfg Config, secrets Secrets, msg Message) Receipt {
	payload := make(map[string]any)
	if secrets.SigningSecret != "" {
		ts := c.now().UTC().Unix()
		payload["timestamp"] = strconv.FormatInt(ts, 10)
		payload["sign"] = ComputeWebhookSign(secrets.SigningSecret, ts)
	}
	if cfg.MsgFormat == FormatText {
		payload["msg_type"] = "text"
		payload["content"] = map[string]string{
			"text": BuildPlainText(msg),
		}
	} else {
		payload["msg_type"] = "interactive"
		payload["card"] = BuildInteractiveCard(msg)
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "marshal_failed", ErrorMessage: "failed to encode Feishu webhook body"}
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, cfg.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "invalid_request", ErrorMessage: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "Aboard-Notification-Feishu/1.0")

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
			ErrorMessage: fmt.Sprintf("Feishu webhook response interrupted after HTTP %d: %v", resp.StatusCode, readErr),
		}
	}

	return parseFeishuDeliveryResponse(resp.StatusCode, respBody)
}

func (c *Client) deliverApp(ctx context.Context, cfg Config, secrets Secrets, msg Message) Receipt {
	appSecret := strings.TrimSpace(secrets.AppSecret)
	if appSecret == "" || containsControlChars(appSecret) {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "missing_credentials",
			ErrorMessage: "appSecret secret is required for Feishu Open Platform app mode",
		}
	}

	// Step 1 (pre-flight): fetch tenant_access_token.
	token, tokenErr := c.getTenantAccessToken(ctx, cfg, appSecret)
	if tokenErr != nil {
		return *tokenErr
	}

	// Step 2: send IM message via /open-apis/im/v1/messages.
	var contentBytes []byte
	var msgType string
	var err error
	if cfg.MsgFormat == FormatText {
		msgType = "text"
		contentBytes, err = json.Marshal(map[string]string{"text": BuildPlainText(msg)})
	} else {
		msgType = "interactive"
		contentBytes, err = json.Marshal(BuildInteractiveCard(msg))
	}
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "marshal_failed", ErrorMessage: "failed to encode Feishu app content"}
	}

	reqBody := map[string]any{
		"receive_id": cfg.ReceiveID,
		"msg_type":   msgType,
		"content":    string(contentBytes),
	}
	if uuid := buildFeishuUUID(msg.IdempotencyKey, msg.OperationID); uuid != "" {
		reqBody["uuid"] = uuid
	}
	encoded, err := json.Marshal(reqBody)
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "marshal_failed", ErrorMessage: "failed to encode Feishu im request"}
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	endpoint := fmt.Sprintf("%s/open-apis/im/v1/messages?receive_id_type=%s", cfg.APIBaseURL, url.QueryEscape(cfg.ReceiveIDType))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "invalid_request", ErrorMessage: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "Aboard-Notification-Feishu/1.0")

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
			ErrorMessage: fmt.Sprintf("Feishu IM API response interrupted after HTTP %d: %v", resp.StatusCode, readErr),
		}
	}

	return parseFeishuDeliveryResponse(resp.StatusCode, respBody)
}

// AuthProbeResult summarizes a non-delivering credential check.
type AuthProbeResult struct {
	Status       string // valid | invalid | expired | unknown
	AccountLabel string
	ExpiresAt    string
	ErrorCode    string
	ErrorMessage string
}

// ProbeAuth validates Feishu app credentials via tenant_access_token or checks webhook readiness.
func (c *Client) ProbeAuth(ctx context.Context, rawCfg Config, secrets Secrets) AuthProbeResult {
	if err := Validate(rawCfg); err != nil {
		return AuthProbeResult{Status: "invalid", ErrorCode: "invalid_config", ErrorMessage: err.Error()}
	}
	cfg := rawCfg.Normalize()
	if cfg.Mode == ModeWebhook {
		return AuthProbeResult{
			Status:       "valid",
			AccountLabel: "FeishuWebhook",
		}
	}
	appSecret := strings.TrimSpace(secrets.AppSecret)
	if appSecret == "" || containsControlChars(appSecret) {
		return AuthProbeResult{Status: "invalid", ErrorCode: "missing_credentials", ErrorMessage: "appSecret secret is required"}
	}
	_, expiresAt, receipt := c.fetchTenantAccessToken(ctx, cfg, appSecret, true)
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
		AccountLabel: "FeishuApp:" + cfg.AppID,
		ExpiresAt:    expiresAt.UTC().Format(time.RFC3339),
	}
}

func (c *Client) getTenantAccessToken(ctx context.Context, cfg Config, appSecret string) (string, *Receipt) {
	tok, _, receipt := c.fetchTenantAccessToken(ctx, cfg, appSecret, false)
	return tok, receipt
}

func (c *Client) fetchTenantAccessToken(ctx context.Context, cfg Config, appSecret string, forceRefresh bool) (string, time.Time, *Receipt) {
	cacheKey := cfg.APIBaseURL + "|" + cfg.AppID + "|" + hashSecret(appSecret)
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
		"app_id":     cfg.AppID,
		"app_secret": appSecret,
	})
	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	endpoint := cfg.APIBaseURL + "/open-apis/auth/v3/tenant_access_token/internal"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", time.Time{}, &Receipt{Status: StatusRejected, ErrorCode: "invalid_request", ErrorMessage: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "Aboard-Notification-Feishu/1.0")

	resp, err := c.httpClient(cfg).Do(req)
	if err != nil {
		if errors.Is(err, errPrivateAddressBlocked) {
			return "", time.Time{}, &Receipt{Status: StatusRejected, ErrorCode: "ssrf_blocked", ErrorMessage: err.Error()}
		}
		return "", time.Time{}, &Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "auth_transport_failed",
			ErrorMessage: fmt.Sprintf("failed to fetch Feishu tenant_access_token: %v", err),
		}
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if readErr != nil {
		return "", time.Time{}, &Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "auth_read_failed",
			ErrorMessage: fmt.Sprintf("failed reading Feishu auth response: %v", readErr),
		}
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		return "", time.Time{}, &Receipt{Status: StatusFailed, Retryable: true, ErrorCode: "rate_limited", ErrorMessage: "Feishu auth rate limited (HTTP 429)"}
	}
	if resp.StatusCode >= 500 {
		return "", time.Time{}, &Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    fmt.Sprintf("auth_http_%d", resp.StatusCode),
			ErrorMessage: formatHTTPError("Feishu auth", resp.StatusCode, body),
		}
	}

	var raw struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int    `json:"expire"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return "", time.Time{}, &Receipt{Status: StatusFailed, Retryable: true, ErrorCode: "auth_invalid_response", ErrorMessage: "Feishu auth returned invalid JSON"}
	}
	if resp.StatusCode >= 400 || raw.Code != 0 || strings.TrimSpace(raw.TenantAccessToken) == "" {
		return "", time.Time{}, &Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("feishu_auth_%d", raw.Code),
			ErrorMessage: fmt.Sprintf("Feishu tenant_access_token rejected (http=%d code=%d): %s", resp.StatusCode, raw.Code, strings.TrimSpace(raw.Msg)),
		}
	}

	ttl := raw.Expire
	if ttl <= 0 {
		ttl = 3600
	}
	token := strings.TrimSpace(raw.TenantAccessToken)
	expiresAt := now.Add(time.Duration(ttl) * time.Second)

	c.mu.Lock()
	if c.tokens == nil {
		c.tokens = make(map[string]cachedTenantToken)
	}
	c.tokens[cacheKey] = cachedTenantToken{
		token:     token,
		expiresAt: expiresAt,
	}
	c.mu.Unlock()

	return token, expiresAt, nil
}

func parseFeishuDeliveryResponse(httpStatus int, body []byte) Receipt {
	if httpStatus >= 500 {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("upstream_%d", httpStatus),
			ErrorMessage: formatHTTPError("Feishu", httpStatus, body),
		}
	}

	var parsed struct {
		Code          int    `json:"code"`
		Msg           string `json:"msg"`
		StatusCode    int    `json:"StatusCode"`
		StatusMessage string `json:"StatusMessage"`
		Data          struct {
			MessageID string `json:"message_id"`
		} `json:"data"`
	}
	hasJSON := len(bytes.TrimSpace(body)) > 0 && json.Unmarshal(body, &parsed) == nil

	if httpStatus == http.StatusTooManyRequests || (hasJSON && (parsed.Code == 11232 || parsed.Code == 99991400 || parsed.StatusCode == 11232)) {
		return Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "rate_limited",
			ErrorMessage: formatHTTPError("Feishu rate limited", httpStatus, body),
		}
	}

	if httpStatus >= 400 && httpStatus < 500 {
		errCode := fmt.Sprintf("http_%d", httpStatus)
		if hasJSON && parsed.Code != 0 {
			errCode = fmt.Sprintf("feishu_%d", parsed.Code)
		}
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    errCode,
			ErrorMessage: formatHTTPError("Feishu", httpStatus, body),
		}
	}

	if httpStatus < 200 || httpStatus >= 300 {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("upstream_%d", httpStatus),
			ErrorMessage: formatHTTPError("Feishu", httpStatus, body),
		}
	}

	if hasJSON {
		code := parsed.Code
		msgText := strings.TrimSpace(parsed.Msg)
		if code == 0 && parsed.StatusCode != 0 {
			code = parsed.StatusCode
			msgText = strings.TrimSpace(parsed.StatusMessage)
		}
		if code != 0 {
			errCode := fmt.Sprintf("feishu_%d", code)
			if code == 19021 {
				errCode = "sign_mismatch"
			}
			return Receipt{
				Status:       StatusRejected,
				Retryable:    false,
				ErrorCode:    errCode,
				ErrorMessage: fmt.Sprintf("Feishu rejected message (code=%d): %s", code, msgText),
			}
		}
		return Receipt{
			Status:          StatusDelivered,
			RemoteMessageID: strings.TrimSpace(parsed.Data.MessageID),
			Retryable:       false,
		}
	}

	return Receipt{
		Status:    StatusDelivered,
		Retryable: false,
	}
}

func buildFeishuUUID(idempotencyKey, operationID string) string {
	raw := strings.TrimSpace(idempotencyKey)
	if raw == "" {
		raw = strings.TrimSpace(operationID)
	}
	if raw == "" {
		return ""
	}
	if len(raw) <= 50 && !containsControlChars(raw) {
		return raw
	}
	sum := sha256.Sum256([]byte(raw))
	return "ab-" + hex.EncodeToString(sum[:20])
}

func cardHeaderTemplate(severity string, actionRequired bool) string {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical":
		return "red"
	case "warning":
		return "orange"
	default:
		if actionRequired {
			return "orange"
		}
		return "blue"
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
	if trimmed == "" || containsControlChars(trimmed) {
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

func hashSecret(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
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

func validateURL(field, raw string, allowInsecureHTTP, allowPrivate bool) error {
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

func classifyDeliveryTransportError(err error) Receipt {
	if errors.Is(err, context.DeadlineExceeded) {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_timeout",
			ErrorMessage: "Feishu request timed out; remote delivery state is unknown",
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_timeout",
			ErrorMessage: "Feishu network timeout; remote delivery state is unknown",
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_eof",
			ErrorMessage: "Feishu connection closed unexpectedly; remote delivery state is unknown",
		}
	}
	return Receipt{
		Status:       StatusUnknown,
		Retryable:    false,
		ErrorCode:    "transport_error",
		ErrorMessage: fmt.Sprintf("Feishu delivery failed with ambiguous outcome: %v", err),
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
