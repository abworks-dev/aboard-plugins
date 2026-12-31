package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/abworks-dev/aboard-host/pluginsdk/notification"
	"github.com/abworks-dev/aboard-plugins/plugins/notification/telegram/channel"
)

type telegramWorker struct {
	client *channel.Client
}

func newWorker() *telegramWorker {
	return &telegramWorker{client: channel.NewClient()}
}

func (w *telegramWorker) Describe() notification.DescribeResponse {
	return notification.DescribeResponse{
		Contract:    notification.Contract,
		ChannelType: "telegram",
		DisplayName: "Telegram 机器人",
		Scope:       notification.ScopeBoth,
		Capabilities: []notification.Capability{
			notification.CapabilityValidateConfig,
			notification.CapabilityTestSend,
			notification.CapabilityDeliver,
		},
		ConfigFields: []notification.FieldSpec{
			{
				Key:         "chatId",
				Label:       "目标会话标识（Chat ID）",
				Type:        "string",
				Required:    true,
				Placeholder: "-1001234567890",
				Description: "支持数字会话/群组 ID 或公开频道用户名（如 @channel_name）。",
			},
			{
				Key:         "messageThreadId",
				Label:       "话题线程编号（可选）",
				Type:        "integer",
				Required:    false,
				Placeholder: "0",
				Description: "向超级群组指定话题（Forum Topic）发送消息时填写正整数编号。",
			},
			{
				Key:         "parseMode",
				Label:       "消息格式",
				Type:        "enum",
				Required:    false,
				Options:     []string{channel.ParseModeHTML, channel.ParseModePlain},
				Description: "安全转义 HTML（HTML）或纯文本（plain）。",
			},
			{
				Key:         "disableWebPagePreview",
				Label:       "关闭链接预览",
				Type:        "boolean",
				Required:    false,
				Description: "开启后不在 Telegram 客户端展开消息中的网页链接预览。",
			},
			{
				Key:         "disableNotification",
				Label:       "静默发送",
				Type:        "boolean",
				Required:    false,
				Description: "开启后以无声音通知形式投递。",
			},
			{
				Key:         "apiBaseUrl",
				Label:       "Bot API 服务地址",
				Type:        "url",
				Required:    false,
				Placeholder: channel.DefaultAPIBaseURL,
				Description: "默认 https://api.telegram.org，支持自建 HTTPS Bot API 服务（禁止附带令牌路径）。",
			},
			{
				Key:         "timeoutSeconds",
				Label:       "请求超时（秒）",
				Type:        "integer",
				Required:    false,
				Placeholder: "15",
				Description: "允许范围 1..60 秒，默认 15 秒。",
			},
		},
		SecretFields: []notification.FieldSpec{
			{
				Key:         "botToken",
				Label:       "Bot Token",
				Type:        "string",
				Required:    true,
				Description: "由 BotFather 签发的机器人令牌，由本机服务加密保管，不写入明文配置或错误日志。",
			},
		},
		RedactionLevels: []notification.RedactionLevel{
			notification.RedactionMinimal,
			notification.RedactionStandard,
			notification.RedactionFull,
		},
	}
}

func (w *telegramWorker) ValidateConfig(_ context.Context, req notification.ValidateConfigRequest) (notification.ValidateConfigResponse, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "config", Code: "invalid_config", Message: "invalid Telegram configuration JSON"},
			},
		}, nil
	}
	if err := channel.Validate(cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{
					Field:   classifyTelegramField(err.Error()),
					Code:    "invalid_value",
					Message: notification.SanitizeMessage(err.Error(), req.Secrets),
				},
			},
		}, nil
	}
	if !req.HasSecret("botToken") {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "botToken", Code: "missing_secret", Message: "botToken secret is required"},
			},
		}, nil
	}
	if len(req.Secrets) > 0 {
		if err := channel.ValidateSecrets(extractSecrets(req.Secrets), false); err != nil {
			return notification.ValidateConfigResponse{
				Valid: false,
				Issues: []notification.ValidationIssue{
					{
						Field:   "botToken",
						Code:    "invalid_secret",
						Message: notification.SanitizeMessage(err.Error(), req.Secrets),
					},
				},
			}, nil
		}
	}
	return notification.ValidateConfigResponse{Valid: true}, nil
}

func (w *telegramWorker) TestSend(ctx context.Context, req notification.TestSendRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid Telegram configuration JSON",
		}, nil
	}
	secrets := extractSecrets(req.Secrets)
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

func (w *telegramWorker) Deliver(ctx context.Context, req notification.DeliverRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid Telegram configuration JSON",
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
	return toSDKReceipt(w.client.Deliver(ctx, cfg, extractSecrets(req.Secrets), msg), req.Secrets), nil
}

func extractSecrets(m map[string]string) channel.Secrets {
	return channel.Secrets{
		BotToken: m["botToken"],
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

func classifyTelegramField(errMsg string) string {
	low := strings.ToLower(errMsg)
	switch {
	case strings.Contains(low, "bottoken"):
		return "botToken"
	case strings.Contains(low, "chatid"):
		return "chatId"
	case strings.Contains(low, "messagethreadid"):
		return "messageThreadId"
	case strings.Contains(low, "parsemode"):
		return "parseMode"
	case strings.Contains(low, "apibaseurl"), strings.Contains(low, "https"), strings.Contains(low, "private"), strings.Contains(low, "host"):
		return "apiBaseUrl"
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
		fmt.Fprintln(os.Stderr, "telegram notification worker failed")
		os.Exit(1)
	}
}
