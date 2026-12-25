package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/abworks-dev/aboard-host/pluginsdk/notification"
	"github.com/abworks-dev/aboard-plugins/plugins/notification/wechat-clawbot/channel"
)

type clawbotWorker struct {
	client *channel.Client
}

func newWorker() *clawbotWorker {
	return &clawbotWorker{client: channel.NewClient()}
}

func (w *clawbotWorker) Describe() notification.DescribeResponse {
	return notification.DescribeResponse{
		Contract:    notification.Contract,
		ChannelType: "wechat-clawbot",
		DisplayName: "微信 ClawBot (iLink)",
		Scope:       notification.ScopeBoth,
		Capabilities: []notification.Capability{
			notification.CapabilityValidateConfig,
			notification.CapabilityTestSend,
			notification.CapabilityDeliver,
			notification.CapabilityQRInit,
			notification.CapabilityQRStatus,
		},
		ConfigFields: []notification.FieldSpec{
			{
				Key:         "baseUrl",
				Label:       "iLink 服务地址",
				Type:        "url",
				Required:    false,
				Placeholder: channel.DefaultBaseURL,
				Description: "默认 https://ilinkai.weixin.qq.com，可配置代理或测试地址。",
			},
			{
				Key:         "ilinkBotId",
				Label:       "iLink Bot ID",
				Type:        "string",
				Required:    true,
				Placeholder: "bot-xxx@im.bot",
				Description: "扫码绑定后获得的 ClawBot 机器人标识。",
			},
			{
				Key:         "targetUserId",
				Label:       "接收用户 ID",
				Type:        "string",
				Required:    true,
				Placeholder: "user-xxx@im.wechat",
				Description: "目标微信用户或会话 Peer ID。",
			},
			{
				Key:         "splitMode",
				Label:       "长消息策略",
				Type:        "enum",
				Required:    false,
				Options:     []string{channel.SplitModeChunk, channel.SplitModeTruncate},
				Description: "超过 4000 字符时自动安全分片（chunk）或截断并提示（truncate）。",
			},
			{
				Key:         "maxChunkRunes",
				Label:       "单条最大字符数",
				Type:        "integer",
				Required:    false,
				Placeholder: "4000",
				Description: "允许范围 200..4000 字符，默认 4000。",
			},
		},
		SecretFields: []notification.FieldSpec{
			{
				Key:         "botToken",
				Label:       "iLink Bot Token",
				Type:        "string",
				Required:    true,
				Description: "由微信扫码绑定下发并由 Host 加密托管的 bot_token。",
			},
		},
		RedactionLevels: []notification.RedactionLevel{
			notification.RedactionMinimal,
			notification.RedactionStandard,
			notification.RedactionFull,
		},
	}
}

func (w *clawbotWorker) ValidateConfig(_ context.Context, req notification.ValidateConfigRequest) (notification.ValidateConfigResponse, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{
					Field:   "config",
					Code:    "invalid_config",
					Message: "invalid WeChat ClawBot configuration JSON",
				},
			},
		}, nil
	}
	if err := channel.Validate(cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{
					Field:   classifyClawBotField(err.Error()),
					Code:    "invalid_value",
					Message: notification.SanitizeMessage(err.Error(), req.Secrets),
				},
			},
		}, nil
	}
	if !cfg.AllowPendingBind && !req.HasSecret("botToken") {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{
					Field:   "botToken",
					Code:    "missing_secret",
					Message: "botToken secret is required (or complete QR binding first)",
				},
			},
		}, nil
	}
	return notification.ValidateConfigResponse{Valid: true}, nil
}

func (w *clawbotWorker) TestSend(ctx context.Context, req notification.TestSendRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid WeChat ClawBot configuration JSON",
		}, nil
	}
	secrets := channel.Secrets{BotToken: req.Secrets["botToken"]}
	if req.Title != "" || req.Message != "" {
		msg := channel.Message{
			OperationID:    req.OperationID,
			IdempotencyKey: req.OperationID,
			NotificationID: req.OperationID,
			Scope:          string(req.Scope),
			WorkspaceID:    req.WorkspaceID,
			WorkspaceName:  req.WorkspaceName,
			Category:       "system",
			Severity:       "info",
			Title:          req.Title,
			Summary:        req.Message,
			DeepLink:       req.DeepLink,
			CreatedAt:      req.CreatedAt,
			RedactionLevel: string(req.RedactionLevel),
		}
		return toSDKReceipt(w.client.Deliver(ctx, cfg, secrets, msg), req.Secrets), nil
	}
	return toSDKReceipt(w.client.TestSend(ctx, cfg, secrets, string(req.Scope), req.WorkspaceID, req.WorkspaceName), req.Secrets), nil
}

func (w *clawbotWorker) Deliver(ctx context.Context, req notification.DeliverRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid WeChat ClawBot configuration JSON",
		}, nil
	}
	msg := channel.Message{
		OperationID:    req.OperationID,
		IdempotencyKey: req.IdempotencyKey,
		NotificationID: req.NotificationID,
		Scope:          string(req.Scope),
		WorkspaceID:    req.WorkspaceID,
		WorkspaceName:  req.WorkspaceName,
		Category:       req.Category,
		Severity:       string(req.Severity),
		ActionRequired: req.ActionRequired,
		Title:          req.Title,
		Summary:        req.Summary,
		DeepLink:       req.DeepLink,
		CreatedAt:      req.CreatedAt,
		RedactionLevel: string(req.RedactionLevel),
	}
	return toSDKReceipt(w.client.Deliver(ctx, cfg, channel.Secrets{BotToken: req.Secrets["botToken"]}, msg), req.Secrets), nil
}

func (w *clawbotWorker) QRInit(ctx context.Context, req notification.QRInitRequest) (notification.QRInitResponse, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.QRInitResponse{}, notification.ErrInvalid
	}
	res, err := w.client.GetBotQRCode(ctx, cfg)
	if err != nil {
		return notification.QRInitResponse{}, err
	}
	qrContent := strings.TrimSpace(res.QRCodeImgContent)
	if qrContent == "" {
		qrContent = res.QRCode
	}
	out := notification.QRInitResponse{
		SessionID:           res.QRCode,
		QRContent:           qrContent,
		PollIntervalSeconds: 2,
	}
	if res.ExpiresInSeconds > 0 {
		out.ExpiresAt = time.Now().UTC().Add(time.Duration(res.ExpiresInSeconds) * time.Second).Format(time.RFC3339)
	}
	return out, nil
}

func (w *clawbotWorker) QRStatus(ctx context.Context, req notification.QRStatusRequest) (notification.QRStatusResponse, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.QRStatusResponse{
			Status:       notification.QRStatusFailed,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid WeChat ClawBot configuration JSON",
		}, nil
	}
	res, err := w.client.GetQRCodeStatus(ctx, cfg, req.SessionID)
	if err != nil {
		return notification.QRStatusResponse{
			Status:       notification.QRStatusUnknown,
			ErrorCode:    "qr_poll_failed",
			ErrorMessage: notification.SanitizeMessage(err.Error(), req.Secrets),
		}, nil
	}
	switch res.Status {
	case "wait", "pending":
		return notification.QRStatusResponse{Status: notification.QRStatusPending}, nil
	case "scaned", "scanned":
		return notification.QRStatusResponse{Status: notification.QRStatusScanned}, nil
	case "expired":
		return notification.QRStatusResponse{Status: notification.QRStatusExpired}, nil
	case "cancelled", "canceled":
		return notification.QRStatusResponse{Status: notification.QRStatusCancelled}, nil
	case "confirmed":
		if res.BotToken == "" {
			return notification.QRStatusResponse{
				Status:       notification.QRStatusFailed,
				ErrorCode:    "missing_bot_token",
				ErrorMessage: "iLink confirmed QR login without returning bot_token",
			}, nil
		}
		cfgUpdates := make(map[string]string)
		if res.IlinkBotID != "" {
			cfgUpdates["ilinkBotId"] = res.IlinkBotID
		}
		if res.IlinkUserID != "" {
			cfgUpdates["targetUserId"] = res.IlinkUserID
		}
		if res.BaseURL != "" {
			cfgUpdates["baseUrl"] = res.BaseURL
		}
		return notification.QRStatusResponse{
			Status:        notification.QRStatusConfirmed,
			AccountLabel:  res.IlinkBotID,
			ConfigUpdates: cfgUpdates,
			SecretUpdates: map[string]string{
				"botToken": res.BotToken,
			},
		}, nil
	default:
		return notification.QRStatusResponse{
			Status:       notification.QRStatusUnknown,
			ErrorCode:    "unknown_qr_status",
			ErrorMessage: notification.SanitizeMessage("unrecognized iLink QR status: "+res.Status, req.Secrets),
		}, nil
	}
}

func toSDKReceipt(r channel.Receipt, secrets map[string]string) notification.DeliveryReceipt {
	remoteID := notification.SanitizeMessage(r.RemoteMessageID, secrets)
	if len(remoteID) > 256 {
		remoteID = remoteID[:256]
	}
	status := notification.DeliveryStatus(r.Status)
	if status == notification.StatusDelivered {
		return notification.DeliveryReceipt{
			Status:          notification.StatusDelivered,
			RemoteMessageID: remoteID,
		}
	}
	code := r.ErrorCode
	if code == "" {
		code = "delivery_error"
	}
	retryable := r.Retryable
	if status == notification.StatusRejected || status == notification.StatusUnknown {
		retryable = false
	}
	return notification.DeliveryReceipt{
		Status:          status,
		RemoteMessageID: remoteID,
		Retryable:       retryable,
		ErrorCode:       code,
		ErrorMessage:    notification.SanitizeMessage(r.ErrorMessage, secrets),
	}
}

func classifyClawBotField(errMsg string) string {
	low := strings.ToLower(errMsg)
	switch {
	case strings.Contains(low, "baseurl"), strings.Contains(low, "https"), strings.Contains(low, "private"):
		return "baseUrl"
	case strings.Contains(low, "ilinkbotid"):
		return "ilinkBotId"
	case strings.Contains(low, "targetuserid"):
		return "targetUserId"
	case strings.Contains(low, "maxchunkrunes"):
		return "maxChunkRunes"
	case strings.Contains(low, "splitmode"):
		return "splitMode"
	case strings.Contains(low, "timeout"):
		return "timeoutSeconds"
	default:
		return "config"
	}
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	if err := notification.ServeStdio(context.Background(), newWorker()); err != nil {
		fmt.Fprintln(os.Stderr, "wechat clawbot notification worker failed")
		os.Exit(1)
	}
}
