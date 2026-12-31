package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/abworks-dev/aboard-host/pluginsdk/notification"
	"github.com/abworks-dev/aboard-plugins/plugins/notification/dingtalk/channel"
)

type dingtalkWorker struct {
	client *channel.Client
}

func newWorker() *dingtalkWorker {
	return &dingtalkWorker{client: channel.NewClient()}
}

func (w *dingtalkWorker) Describe() notification.DescribeResponse {
	return notification.DescribeResponse{
		Contract:    notification.Contract,
		ChannelType: "dingtalk",
		DisplayName: "钉钉自定义机器人",
		Scope:       notification.ScopeBoth,
		Capabilities: []notification.Capability{
			notification.CapabilityValidateConfig,
			notification.CapabilityTestSend,
			notification.CapabilityDeliver,
		},
		ConfigFields: []notification.FieldSpec{
			{
				Key:         "webhookUrl",
				Label:       "群机器人接口地址",
				Type:        "url",
				Required:    false,
				Placeholder: channel.DefaultWebhookURL,
				Description: "默认 https://oapi.dingtalk.com/robot/send，请勿在地址中附带访问令牌或签名参数。",
			},
			{
				Key:         "msgFormat",
				Label:       "消息样式",
				Type:        "enum",
				Required:    false,
				Options:     []string{channel.FormatMarkdown, channel.FormatText},
				Description: "Markdown 卡片（markdown）或纯文本（text）。",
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
				Key:         "accessToken",
				Label:       "机器人访问令牌",
				Type:        "string",
				Required:    true,
				Description: "钉钉自定义群机器人 Webhook 中的 access_token，由本机服务加密保管。",
			},
			{
				Key:         "signingSecret",
				Label:       "加签密钥（SEC 开头）",
				Type:        "string",
				Required:    false,
				Description: "可选 HMAC-SHA256 加签密钥（SEC...），强烈建议在钉钉机器人安全设置中启用。",
			},
		},
		RedactionLevels: []notification.RedactionLevel{
			notification.RedactionMinimal,
			notification.RedactionStandard,
			notification.RedactionFull,
		},
	}
}

func (w *dingtalkWorker) ValidateConfig(_ context.Context, req notification.ValidateConfigRequest) (notification.ValidateConfigResponse, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "config", Code: "invalid_config", Message: "invalid DingTalk configuration JSON"},
			},
		}, nil
	}
	if err := channel.Validate(cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{
					Field:   classifyDingTalkField(err.Error()),
					Code:    "invalid_value",
					Message: notification.SanitizeMessage(err.Error(), req.Secrets),
				},
			},
		}, nil
	}
	if !req.HasSecret("accessToken") {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "accessToken", Code: "missing_secret", Message: "accessToken secret is required"},
			},
		}, nil
	}
	if len(req.Secrets) > 0 {
		if err := channel.ValidateSecrets(extractSecrets(req.Secrets), false); err != nil {
			return notification.ValidateConfigResponse{
				Valid: false,
				Issues: []notification.ValidationIssue{
					{
						Field:   classifyDingTalkField(err.Error()),
						Code:    "invalid_secret",
						Message: notification.SanitizeMessage(err.Error(), req.Secrets),
					},
				},
			}, nil
		}
	}
	var warnings []string
	if !req.HasSecret("signingSecret") {
		warnings = append(warnings, "未配置加签密钥，建议在钉钉自定义机器人安全设置中开启加签校验。")
	}
	return notification.ValidateConfigResponse{Valid: true, Warnings: warnings}, nil
}

func (w *dingtalkWorker) TestSend(ctx context.Context, req notification.TestSendRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid DingTalk configuration JSON",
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

func (w *dingtalkWorker) Deliver(ctx context.Context, req notification.DeliverRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid DingTalk configuration JSON",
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
		AccessToken:   m["accessToken"],
		SigningSecret: m["signingSecret"],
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

func classifyDingTalkField(errMsg string) string {
	low := strings.ToLower(errMsg)
	switch {
	case strings.Contains(low, "accesstoken"):
		return "accessToken"
	case strings.Contains(low, "signingsecret"):
		return "signingSecret"
	case strings.Contains(low, "webhookurl"), strings.Contains(low, "https"), strings.Contains(low, "private"), strings.Contains(low, "host"):
		return "webhookUrl"
	case strings.Contains(low, "msgformat"):
		return "msgFormat"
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
		fmt.Fprintln(os.Stderr, "dingtalk notification worker failed")
		os.Exit(1)
	}
}
