package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/abworks-dev/aboard-host/pluginsdk/notification"
	"github.com/abworks-dev/aboard-plugins/plugins/notification/feishu/channel"
)

type feishuWorker struct {
	client *channel.Client
}

func newWorker() *feishuWorker {
	return &feishuWorker{client: channel.NewClient()}
}

func (w *feishuWorker) Describe() notification.DescribeResponse {
	return notification.DescribeResponse{
		Contract:    notification.Contract,
		ChannelType: "feishu",
		DisplayName: "飞书 / Lark",
		Scope:       notification.ScopeBoth,
		Capabilities: []notification.Capability{
			notification.CapabilityValidateConfig,
			notification.CapabilityTestSend,
			notification.CapabilityDeliver,
			notification.CapabilityProbeAuth,
		},
		ConfigFields: []notification.FieldSpec{
			{
				Key:         "mode",
				Label:       "接入模式",
				Type:        "enum",
				Required:    false,
				Options:     []string{channel.ModeWebhook, channel.ModeApp},
				Description: "自定义群机器人（webhook）或企业自建应用消息（app）。",
			},
			{
				Key:         "webhookUrl",
				Label:       "群机器人 Webhook 地址",
				Type:        "url",
				Required:    false,
				Placeholder: "https://open.feishu.cn/open-apis/bot/v2/hook/...",
				Description: "webhook 模式下必填。",
			},
			{
				Key:         "appId",
				Label:       "应用 App ID",
				Type:        "string",
				Required:    false,
				Placeholder: "cli_xxxxxxxx",
				Description: "app 模式下必填。",
			},
			{
				Key:         "receiveIdType",
				Label:       "接收方 ID 类型",
				Type:        "enum",
				Required:    false,
				Options:     []string{"open_id", "user_id", "union_id", "email", "chat_id"},
				Description: "app 模式下必填。",
			},
			{
				Key:         "receiveId",
				Label:       "接收方 ID",
				Type:        "string",
				Required:    false,
				Description: "app 模式下必填，对应群聊或用户标识。",
			},
			{
				Key:         "msgFormat",
				Label:       "消息样式",
				Type:        "enum",
				Required:    false,
				Options:     []string{channel.FormatInteractive, channel.FormatText},
				Description: "富交互卡片（interactive）或纯文本（text）。",
			},
			{
				Key:         "apiBaseUrl",
				Label:       "开放平台 API 地址",
				Type:        "url",
				Required:    false,
				Placeholder: channel.DefaultAPIBaseURL,
				Description: "默认 https://open.feishu.cn，Lark 国际版可设为 https://open.larksuite.com。",
			},
		},
		SecretFields: []notification.FieldSpec{
			{
				Key:         "signingSecret",
				Label:       "Webhook 签名密钥",
				Type:        "string",
				Required:    false,
				Description: "webhook 模式开启签名校验时配置。",
			},
			{
				Key:         "appSecret",
				Label:       "应用 App Secret",
				Type:        "string",
				Required:    false,
				Description: "app 模式下必填，由 Host 安全托管。",
			},
		},
		RedactionLevels: []notification.RedactionLevel{
			notification.RedactionMinimal,
			notification.RedactionStandard,
			notification.RedactionFull,
		},
	}
}

func (w *feishuWorker) ValidateConfig(_ context.Context, req notification.ValidateConfigRequest) (notification.ValidateConfigResponse, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "config", Code: "invalid_config", Message: "invalid Feishu configuration JSON"},
			},
		}, nil
	}
	if err := channel.Validate(cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{
					Field:   classifyFeishuField(err.Error()),
					Code:    "invalid_value",
					Message: notification.SanitizeMessage(err.Error(), req.Secrets),
				},
			},
		}, nil
	}
	norm := cfg.Normalize()
	if norm.Mode == channel.ModeApp && !req.HasSecret("appSecret") {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "appSecret", Code: "missing_secret", Message: "appSecret secret is required when mode is 'app'"},
			},
		}, nil
	}
	var warnings []string
	if norm.Mode == channel.ModeWebhook && !req.HasSecret("signingSecret") {
		warnings = append(warnings, "未配置 signingSecret，建议在飞书群机器人中开启签名校验。")
	}
	return notification.ValidateConfigResponse{Valid: true, Warnings: warnings}, nil
}

func (w *feishuWorker) TestSend(ctx context.Context, req notification.TestSendRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid Feishu configuration JSON",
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

func (w *feishuWorker) Deliver(ctx context.Context, req notification.DeliverRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid Feishu configuration JSON",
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

func (w *feishuWorker) ProbeAuth(ctx context.Context, req notification.ProbeAuthRequest) (notification.ProbeAuthResponse, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.ProbeAuthResponse{
			Status:       notification.AuthStatusInvalid,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid Feishu configuration JSON",
		}, nil
	}
	res := w.client.ProbeAuth(ctx, cfg, extractSecrets(req.Secrets))
	if res.Status == "valid" {
		return notification.ProbeAuthResponse{
			Status:       notification.AuthStatusValid,
			AccountLabel: notification.SanitizeMessage(res.AccountLabel, req.Secrets),
			ExpiresAt:    res.ExpiresAt,
		}, nil
	}
	code := res.ErrorCode
	if code == "" {
		code = "auth_failed"
	}
	return notification.ProbeAuthResponse{
		Status:       notification.AuthStatus(res.Status),
		ErrorCode:    code,
		ErrorMessage: notification.SanitizeMessage(res.ErrorMessage, req.Secrets),
	}, nil
}

func extractSecrets(m map[string]string) channel.Secrets {
	return channel.Secrets{
		SigningSecret: m["signingSecret"],
		AppSecret:     m["appSecret"],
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

func classifyFeishuField(errMsg string) string {
	low := strings.ToLower(errMsg)
	switch {
	case strings.Contains(low, "webhookurl"):
		return "webhookUrl"
	case strings.Contains(low, "appid"):
		return "appId"
	case strings.Contains(low, "receiveidtype"):
		return "receiveIdType"
	case strings.Contains(low, "receiveid"):
		return "receiveId"
	case strings.Contains(low, "apibaseurl"):
		return "apiBaseUrl"
	case strings.Contains(low, "msgformat"):
		return "msgFormat"
	case strings.Contains(low, "mode"):
		return "mode"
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
		fmt.Fprintln(os.Stderr, "feishu notification worker failed")
		os.Exit(1)
	}
}
