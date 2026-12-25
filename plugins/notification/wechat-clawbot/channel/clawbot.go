package channel

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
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
	"unicode/utf8"
)

const (
	StatusDelivered = "delivered"
	StatusFailed    = "failed"
	StatusRejected  = "rejected"
	StatusUnknown   = "unknown"

	DefaultBaseURL        = "https://ilinkai.weixin.qq.com"
	DefaultBotType        = "3"
	DefaultMaxChunkRunes  = 4000
	MinChunkRunes         = 200
	MaxChunkRunes         = 4000
	MaxChunksPerMessage   = 5
	DefaultTimeoutSeconds = 15
	MinTimeoutSeconds     = 1
	MaxTimeoutSeconds     = 60
	MaxResponseBytes      = 64 << 10

	SplitModeChunk    = "chunk"
	SplitModeTruncate = "truncate"

	truncationNotice = "\n...（内容过长已截断，请打开 Aboard 查看完整详情）"
)

// Config defines non-secret configuration for the WeChat ClawBot (Tencent iLink) channel.
type Config struct {
	BaseURL             string `json:"baseUrl,omitempty"`
	BotType             string `json:"botType,omitempty"`
	IlinkBotID          string `json:"ilinkBotId,omitempty"`
	TargetUserID        string `json:"targetUserId,omitempty"`
	ContextToken        string `json:"contextToken,omitempty"`
	MaxChunkRunes       int    `json:"maxChunkRunes,omitempty"`
	SplitMode           string `json:"splitMode,omitempty"`
	TimeoutSeconds      int    `json:"timeoutSeconds,omitempty"`
	AllowPendingBind    bool   `json:"allowPendingBind,omitempty"`
	AllowInsecureHTTP   bool   `json:"allowInsecureHttp,omitempty"`
	AllowPrivateNetwork bool   `json:"allowPrivateNetwork,omitempty"`
}

// Secrets carries Host-resolved credentials (never stored in plain config).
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

// QRCodeResult is returned by iLink GET /ilink/bot/get_bot_qrcode.
type QRCodeResult struct {
	QRCode           string `json:"qrcode"`
	QRCodeImgContent string `json:"qrcodeImgContent,omitempty"`
	ExpiresInSeconds int    `json:"expiresInSeconds,omitempty"`
}

// QRStatusResult is returned by iLink GET /ilink/bot/get_qrcode_status.
// Note: BotToken is sensitive credential material and must be stored only in Host secrets.
type QRStatusResult struct {
	Status      string `json:"status"` // wait | scaned | confirmed | expired
	BotToken    string `json:"botToken,omitempty"`
	IlinkBotID  string `json:"ilinkBotId,omitempty"`
	BaseURL     string `json:"baseUrl,omitempty"`
	IlinkUserID string `json:"ilinkUserId,omitempty"`
}

// Client interacts with Tencent WeChat ClawBot iLink endpoints.
type Client struct {
	HTTPClient *http.Client
	Now        func() time.Time
}

// NewClient constructs a WeChat ClawBot iLink client.
func NewClient() *Client {
	return &Client{Now: time.Now}
}

// Normalize applies defaults to a copy of Config.
func (c Config) Normalize() Config {
	out := c
	out.BaseURL = strings.TrimRight(strings.TrimSpace(out.BaseURL), "/")
	if out.BaseURL == "" {
		out.BaseURL = DefaultBaseURL
	}
	out.BotType = strings.TrimSpace(out.BotType)
	if out.BotType == "" {
		out.BotType = DefaultBotType
	}
	out.IlinkBotID = strings.TrimSpace(out.IlinkBotID)
	out.TargetUserID = strings.TrimSpace(out.TargetUserID)
	out.ContextToken = strings.TrimSpace(out.ContextToken)
	if out.MaxChunkRunes == 0 {
		out.MaxChunkRunes = DefaultMaxChunkRunes
	}
	out.SplitMode = strings.ToLower(strings.TrimSpace(out.SplitMode))
	if out.SplitMode == "" {
		out.SplitMode = SplitModeChunk
	}
	if out.TimeoutSeconds == 0 {
		out.TimeoutSeconds = DefaultTimeoutSeconds
	}
	return out
}

// Validate performs silent, side-effect-free validation (C-05).
func Validate(raw Config) error {
	cfg := raw.Normalize()
	if err := validateBaseURL(cfg.BaseURL, cfg.AllowInsecureHTTP, cfg.AllowPrivateNetwork); err != nil {
		return err
	}
	if len(cfg.BotType) > 32 || containsControlChars(cfg.BotType) {
		return errors.New("invalid botType")
	}
	if !cfg.AllowPendingBind {
		if cfg.IlinkBotID == "" {
			return errors.New("ilinkBotId is required (or set allowPendingBind during QR onboarding)")
		}
		if cfg.TargetUserID == "" {
			return errors.New("targetUserId is required (or set allowPendingBind during QR onboarding)")
		}
	}
	if containsControlChars(cfg.IlinkBotID) || len(cfg.IlinkBotID) > 256 {
		return errors.New("invalid ilinkBotId")
	}
	if containsControlChars(cfg.TargetUserID) || len(cfg.TargetUserID) > 256 {
		return errors.New("invalid targetUserId")
	}
	if containsControlChars(cfg.ContextToken) || len(cfg.ContextToken) > 1024 {
		return errors.New("invalid contextToken")
	}
	if raw.MaxChunkRunes < 0 || cfg.MaxChunkRunes < MinChunkRunes || cfg.MaxChunkRunes > MaxChunkRunes {
		return fmt.Errorf("maxChunkRunes must be between %d and %d", MinChunkRunes, MaxChunkRunes)
	}
	if cfg.SplitMode != SplitModeChunk && cfg.SplitMode != SplitModeTruncate {
		return fmt.Errorf("unsupported splitMode %q (allowed: chunk, truncate)", cfg.SplitMode)
	}
	if raw.TimeoutSeconds < 0 || cfg.TimeoutSeconds < MinTimeoutSeconds || cfg.TimeoutSeconds > MaxTimeoutSeconds {
		return fmt.Errorf("timeoutSeconds must be between %d and %d", MinTimeoutSeconds, MaxTimeoutSeconds)
	}
	return nil
}

// GetBotQRCode requests a fresh ClawBot login QR code from iLink.
func (c *Client) GetBotQRCode(ctx context.Context, rawCfg Config) (*QRCodeResult, error) {
	cfg := rawCfg.Normalize()
	if err := validateBaseURL(cfg.BaseURL, cfg.AllowInsecureHTTP, cfg.AllowPrivateNetwork); err != nil {
		return nil, err
	}
	if rawCfg.TimeoutSeconds < 0 || cfg.TimeoutSeconds < MinTimeoutSeconds || cfg.TimeoutSeconds > MaxTimeoutSeconds {
		return nil, fmt.Errorf("timeoutSeconds must be between %d and %d", MinTimeoutSeconds, MaxTimeoutSeconds)
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	endpoint := fmt.Sprintf("%s/ilink/bot/get_bot_qrcode?bot_type=%s", cfg.BaseURL, url.QueryEscape(cfg.BotType))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("iLink-App-ClientVersion", "1")
	req.Header.Set("User-Agent", "Aboard-Notification-WeChatClawBot/1.0")

	resp, err := c.httpClient(cfg).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("iLink get_bot_qrcode returned HTTP %d", resp.StatusCode)
	}
	var raw struct {
		Ret              int    `json:"ret"`
		ErrCode          int    `json:"errcode"`
		ErrMsg           string `json:"errmsg"`
		QRCode           string `json:"qrcode"`
		QRCodeImgContent string `json:"qrcode_img_content"`
		QRCodeURL        string `json:"qrcode_url"`
		ExpiresIn        int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("invalid get_bot_qrcode JSON: %w", err)
	}
	if raw.Ret != 0 || raw.ErrCode != 0 {
		return nil, fmt.Errorf("iLink get_bot_qrcode failed (ret=%d errcode=%d): %s", raw.Ret, raw.ErrCode, raw.ErrMsg)
	}
	if strings.TrimSpace(raw.QRCode) == "" {
		return nil, errors.New("iLink get_bot_qrcode response missing qrcode")
	}
	imgContent := raw.QRCodeImgContent
	if imgContent == "" {
		imgContent = raw.QRCodeURL
	}
	return &QRCodeResult{
		QRCode:           raw.QRCode,
		QRCodeImgContent: imgContent,
		ExpiresInSeconds: raw.ExpiresIn,
	}, nil
}

// GetQRCodeStatus polls the scan/confirm status of a previously issued QR code.
func (c *Client) GetQRCodeStatus(ctx context.Context, rawCfg Config, qrcode string) (*QRStatusResult, error) {
	cfg := rawCfg.Normalize()
	if err := validateBaseURL(cfg.BaseURL, cfg.AllowInsecureHTTP, cfg.AllowPrivateNetwork); err != nil {
		return nil, err
	}
	qrcode = strings.TrimSpace(qrcode)
	if qrcode == "" || containsControlChars(qrcode) || len(qrcode) > 512 {
		return nil, errors.New("valid qrcode token is required")
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	endpoint := fmt.Sprintf("%s/ilink/bot/get_qrcode_status?qrcode=%s", cfg.BaseURL, url.QueryEscape(qrcode))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("iLink-App-ClientVersion", "1")
	req.Header.Set("User-Agent", "Aboard-Notification-WeChatClawBot/1.0")

	resp, err := c.httpClient(cfg).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("iLink get_qrcode_status returned HTTP %d", resp.StatusCode)
	}
	var raw struct {
		Ret         int    `json:"ret"`
		ErrCode     int    `json:"errcode"`
		ErrMsg      string `json:"errmsg"`
		Status      string `json:"status"`
		BotToken    string `json:"bot_token"`
		IlinkBotID  string `json:"ilink_bot_id"`
		BaseURL     string `json:"baseurl"`
		IlinkUserID string `json:"ilink_user_id"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("invalid get_qrcode_status JSON: %w", err)
	}
	if raw.Ret != 0 || raw.ErrCode != 0 {
		return nil, fmt.Errorf("iLink get_qrcode_status failed (ret=%d errcode=%d): %s", raw.Ret, raw.ErrCode, raw.ErrMsg)
	}
	status := strings.ToLower(strings.TrimSpace(raw.Status))
	if status == "" {
		status = "wait"
	}
	return &QRStatusResult{
		Status:      status,
		BotToken:    strings.TrimSpace(raw.BotToken),
		IlinkBotID:  strings.TrimSpace(raw.IlinkBotID),
		BaseURL:     strings.TrimSpace(raw.BaseURL),
		IlinkUserID: strings.TrimSpace(raw.IlinkUserID),
	}, nil
}

// FormatMessage renders a clean plain-text WeChat notification body.
func FormatMessage(msg Message) string {
	var b strings.Builder
	badge := severityBadge(msg.Severity, msg.ActionRequired)
	if badge != "" {
		b.WriteString(badge)
		b.WriteString(" ")
	}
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

	if link := strings.TrimSpace(msg.DeepLink); link != "" {
		b.WriteString("\n\n查看详情：")
		b.WriteString(link)
	}
	if ts := strings.TrimSpace(msg.CreatedAt); ts != "" {
		b.WriteString("\n时间：")
		b.WriteString(ts)
	}
	return b.String()
}

// SplitText safely chunks or truncates UTF-8 text so every chunk is strictly <= maxRunes runes.
func SplitText(text string, maxRunes int, mode string, maxChunks int) []string {
	if maxRunes < MinChunkRunes {
		maxRunes = MinChunkRunes
	}
	if maxRunes > MaxChunkRunes {
		maxRunes = MaxChunkRunes
	}
	if maxChunks <= 0 {
		maxChunks = MaxChunksPerMessage
	}

	runes := []rune(text)
	if len(runes) <= maxRunes {
		return []string{text}
	}

	noticeRunes := []rune(truncationNotice)
	if mode == SplitModeTruncate {
		keep := maxRunes - len(noticeRunes)
		if keep < 1 {
			return []string{string(runes[:maxRunes])}
		}
		return []string{string(runes[:keep]) + truncationNotice}
	}

	// Reserve space for "[1/5]\n" prefix (up to 8 runes).
	const headerReserve = 8
	bodyLimit := maxRunes - headerReserve
	if bodyLimit < 1 {
		bodyLimit = maxRunes
	}

	var parts []string
	remaining := runes
	truncated := false
	for len(remaining) > 0 {
		if len(parts) == maxChunks-1 && len(remaining) > bodyLimit {
			keep := bodyLimit - len(noticeRunes)
			if keep < 1 {
				keep = bodyLimit
			}
			parts = append(parts, string(remaining[:keep])+truncationNotice)
			truncated = true
			break
		}
		if len(remaining) <= bodyLimit {
			parts = append(parts, string(remaining))
			break
		}
		cut := findSafeSplitIndex(remaining, bodyLimit)
		parts = append(parts, string(remaining[:cut]))
		remaining = remaining[cut:]
		// Trim single leading newline after splitting at line break.
		if len(remaining) > 0 && remaining[0] == '\n' {
			remaining = remaining[1:]
		}
	}
	_ = truncated

	if len(parts) == 1 {
		return parts
	}
	total := len(parts)
	out := make([]string, total)
	for i, part := range parts {
		prefix := fmt.Sprintf("[%d/%d]\n", i+1, total)
		candidate := prefix + part
		if utf8.RuneCountInString(candidate) > maxRunes {
			cr := []rune(candidate)
			out[i] = string(cr[:maxRunes])
		} else {
			out[i] = candidate
		}
	}
	return out
}

func findSafeSplitIndex(runes []rune, limit int) int {
	// Prefer splitting on a newline within the last 25% of the chunk window.
	floor := limit * 3 / 4
	for i := limit; i >= floor; i-- {
		if runes[i-1] == '\n' {
			return i - 1
		}
	}
	return limit
}

// TestSend sends a synthetic connectivity probe via WeChat ClawBot iLink.
func (c *Client) TestSend(ctx context.Context, cfg Config, secrets Secrets, scope, workspaceID, workspaceName string) Receipt {
	now := c.now().UTC()
	if scope == "" {
		scope = "console"
	}
	probeID := fmt.Sprintf("clawbot-test-%d", now.UnixNano())
	msg := Message{
		OperationID:    probeID,
		IdempotencyKey: probeID,
		NotificationID: probeID,
		Scope:          scope,
		WorkspaceID:    workspaceID,
		WorkspaceName:  workspaceName,
		Category:       "system",
		Severity:       "info",
		Title:          "Aboard 微信 ClawBot 连通性测试",
		Summary:        "这是一条来自 Aboard 通知中心的微信 ClawBot (iLink) 测试消息，确认收到即表示渠道配置正常。",
		CreatedAt:      now.Format(time.RFC3339),
		RedactionLevel: "minimal",
	}
	return c.Deliver(ctx, cfg, secrets, msg)
}

// Deliver sends a Host-redacted notification via iLink /ilink/bot/sendmessage.
func (c *Client) Deliver(ctx context.Context, rawCfg Config, secrets Secrets, msg Message) Receipt {
	strictCfg := rawCfg
	strictCfg.AllowPendingBind = false
	if err := Validate(strictCfg); err != nil {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "invalid_config",
			ErrorMessage: err.Error(),
		}
	}
	token := strings.TrimSpace(secrets.BotToken)
	if token == "" || containsControlChars(token) {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "missing_credentials",
			ErrorMessage: "valid botToken secret is required for WeChat ClawBot delivery",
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

	cfg := strictCfg.Normalize()
	text := FormatMessage(msg)
	chunks := SplitText(text, cfg.MaxChunkRunes, cfg.SplitMode, MaxChunksPerMessage)

	baseKey := msg.IdempotencyKey
	if baseKey == "" {
		baseKey = msg.OperationID
	}
	if baseKey == "" {
		baseKey = fmt.Sprintf("aboard-%d", c.now().UnixNano())
	}

	var lastRemoteID string
	for i, chunk := range chunks {
		clientID := buildClientID(baseKey, i, len(chunks))
		r := c.sendChunk(ctx, cfg, token, clientID, chunk)
		if r.Status != StatusDelivered {
			if i > 0 {
				// Partial multi-chunk delivery already succeeded: preserve C-07 unknown semantics!
				return Receipt{
					Status:          StatusUnknown,
					RemoteMessageID: lastRemoteID,
					Retryable:       false,
					ErrorCode:       "partial_chunk_delivery",
					ErrorMessage:    fmt.Sprintf("delivered %d/%d chunks before failure (%s): %s", i, len(chunks), r.ErrorCode, r.ErrorMessage),
				}
			}
			return r
		}
		if r.RemoteMessageID != "" {
			lastRemoteID = r.RemoteMessageID
		} else {
			lastRemoteID = clientID
		}
	}

	return Receipt{
		Status:          StatusDelivered,
		RemoteMessageID: lastRemoteID,
		Retryable:       false,
	}
}

func (c *Client) sendChunk(ctx context.Context, cfg Config, botToken, clientID, text string) Receipt {
	payload := map[string]any{
		"msg": map[string]any{
			"from_user_id":  cfg.IlinkBotID,
			"to_user_id":    cfg.TargetUserID,
			"client_id":     clientID,
			"message_type":  2,
			"message_state": 2,
			"item_list": []map[string]any{
				{
					"type": 1,
					"text_item": map[string]any{
						"text": text,
					},
				},
			},
		},
		"base_info": map[string]any{
			"channel_version": "1.0.0",
		},
	}
	if cfg.ContextToken != "" {
		payload["msg"].(map[string]any)["context_token"] = cfg.ContextToken
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "marshal_failed", ErrorMessage: "failed to encode iLink message"}
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	endpoint := cfg.BaseURL + "/ilink/bot/sendmessage"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Receipt{Status: StatusRejected, ErrorCode: "invalid_request", ErrorMessage: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("AuthorizationType", "ilink_bot_token")
	req.Header.Set("Authorization", "Bearer "+botToken)
	req.Header.Set("X-WECHAT-UIN", randomWeChatUIN())
	req.Header.Set("Idempotency-Key", clientID)
	req.Header.Set("User-Agent", "Aboard-Notification-WeChatClawBot/1.0")

	resp, err := c.httpClient(cfg).Do(req)
	if err != nil {
		if errors.Is(err, errPrivateAddressBlocked) {
			return Receipt{Status: StatusRejected, ErrorCode: "ssrf_blocked", ErrorMessage: err.Error()}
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
			ErrorMessage: fmt.Sprintf("iLink response interrupted after HTTP %d: %v", resp.StatusCode, readErr),
		}
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "auth_failed",
			ErrorMessage: fmt.Sprintf("iLink rejected bot_token (HTTP %d)", resp.StatusCode),
		}
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return Receipt{
			Status:       StatusFailed,
			Retryable:    true,
			ErrorCode:    "rate_limited",
			ErrorMessage: "iLink rate limit exceeded (HTTP 429)",
		}
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("http_%d", resp.StatusCode),
			ErrorMessage: formatHTTPError(resp.StatusCode, respBody),
		}
	}
	if resp.StatusCode >= 500 || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("upstream_%d", resp.StatusCode),
			ErrorMessage: formatHTTPError(resp.StatusCode, respBody),
		}
	}

	var apiResp struct {
		Ret     int    `json:"ret"`
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
		MsgID   string `json:"msg_id"`
	}
	if len(bytes.TrimSpace(respBody)) > 0 {
		if err := json.Unmarshal(respBody, &apiResp); err != nil {
			return Receipt{
				Status:       StatusUnknown,
				Retryable:    false,
				ErrorCode:    "invalid_response",
				ErrorMessage: "iLink returned non-JSON HTTP 200 response",
			}
		}
	}
	if apiResp.Ret == -14 || apiResp.ErrCode == -14 {
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    "session_expired",
			ErrorMessage: "WeChat ClawBot iLink session expired; re-scan QR code to refresh bot_token",
		}
	}
	if apiResp.Ret != 0 || apiResp.ErrCode != 0 {
		code := apiResp.Ret
		if code == 0 {
			code = apiResp.ErrCode
		}
		return Receipt{
			Status:       StatusRejected,
			Retryable:    false,
			ErrorCode:    fmt.Sprintf("ilink_%d", code),
			ErrorMessage: fmt.Sprintf("iLink rejected message (code=%d): %s", code, strings.TrimSpace(apiResp.ErrMsg)),
		}
	}

	remoteID := strings.TrimSpace(apiResp.MsgID)
	if remoteID == "" {
		remoteID = clientID
	}
	return Receipt{
		Status:          StatusDelivered,
		RemoteMessageID: remoteID,
		Retryable:       false,
	}
}

func buildClientID(baseKey string, chunkIdx, totalChunks int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s#%d/%d", baseKey, chunkIdx+1, totalChunks)))
	return "aboard-" + hex.EncodeToString(sum[:12])
}

func randomWeChatUIN() string {
	var buf [4]byte
	_, _ = rand.Read(buf[:])
	val := binary.BigEndian.Uint32(buf[:])
	return base64.StdEncoding.EncodeToString([]byte(strconv.FormatUint(uint64(val), 10)))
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

func validateBaseURL(raw string, allowInsecureHTTP, allowPrivate bool) error {
	if raw == "" || containsControlChars(raw) {
		return errors.New("baseUrl is invalid")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid baseUrl: %w", err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && !(scheme == "http" && allowInsecureHTTP) {
		return errors.New("baseUrl must use https scheme")
	}
	if parsed.Host == "" || parsed.Hostname() == "" {
		return errors.New("baseUrl must include a host")
	}
	if parsed.User != nil {
		return errors.New("baseUrl must not embed credentials")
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

func classifyTransportError(err error) Receipt {
	if errors.Is(err, context.DeadlineExceeded) {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_timeout",
			ErrorMessage: "iLink request timed out; remote delivery state is unknown",
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_timeout",
			ErrorMessage: "iLink network timeout; remote delivery state is unknown",
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return Receipt{
			Status:       StatusUnknown,
			Retryable:    false,
			ErrorCode:    "transport_eof",
			ErrorMessage: "iLink connection closed unexpectedly; remote delivery state is unknown",
		}
	}
	return Receipt{
		Status:       StatusUnknown,
		Retryable:    false,
		ErrorCode:    "transport_error",
		ErrorMessage: fmt.Sprintf("iLink transport failed with ambiguous outcome: %v", err),
	}
}

func formatHTTPError(status int, body []byte) string {
	snippet := strings.TrimSpace(string(body))
	snippet = strings.ReplaceAll(snippet, "\r", " ")
	snippet = strings.ReplaceAll(snippet, "\n", " ")
	if len(snippet) > 200 {
		snippet = snippet[:200] + "..."
	}
	if snippet == "" {
		return fmt.Sprintf("iLink returned HTTP %d", status)
	}
	return fmt.Sprintf("iLink returned HTTP %d: %s", status, snippet)
}

func containsControlChars(s string) bool {
	for _, r := range s {
		if r == '\r' || r == '\n' || r == 0 || (r < 0x20 && r != '\t') || r == 0x7f {
			return true
		}
	}
	return false
}
