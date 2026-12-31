package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/abworks-dev/aboard-host/pluginsdk/notification"
	"github.com/abworks-dev/aboard-plugins/plugins/notification/wecom/channel"
)

type wecomWorker struct {
	client *channel.Client
}

func newWorker() *wecomWorker {
	return &wecomWorker{client: channel.NewClient()}
}

func (w *wecomWorker) Describe() notification.DescribeResponse {
	return notification.DescribeResponse{
		Contract:    notification.Contract,
		ChannelType: "wecom",
		DisplayName: "企业微信群机器人",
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
				Description: "默认 https://qyapi.weixin.qq.com/cgi-bin/webhook/send，请勿在地址中附带 key 参数。",
			},
			{
				Key:         "msgFormat",
				Label:       "消息样式",
				Type:        "enum",
				Required:    false,
				Options:     []string{channel.FormatMarkdown, channel.FormatText},
				Description: "Markdown（markdown）或纯文本（text）。",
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
				Key:         "webhookKey",
				Label:       "群机器人密钥（Key）",
				Type:        "string",
				Required:    true,
				Description: "企业微信群机器人 Webhook 中的 key 值，由本机服务加密保管。",
			},
		},
		RedactionLevels: []notification.RedactionLevel{
			notification.RedactionMinimal,
			notification.RedactionStandard,
			notification.RedactionFull,
		},
	}
}

func (w *wecomWorker) ValidateConfig(_ context.Context, req notification.ValidateConfigRequest) (notification.ValidateConfigResponse, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "config", Code: "invalid_config", Message: "invalid WeCom configuration JSON"},
			},
		}, nil
	}
	if err := channel.Validate(cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{
					Field:   classifyWeComField(err.Error()),
					Code:    "invalid_value",
					Message: notification.SanitizeMessage(err.Error(), req.Secrets),
				},
			},
		}, nil
	}
	if !req.HasSecret("webhookKey") {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "webhookKey", Code: "missing_secret", Message: "webhookKey secret is required"},
			},
		}, nil
	}
	if len(req.Secrets) > 0 {
		if err := channel.ValidateSecrets(extractSecrets(req.Secrets), false); err != nil {
			return notification.ValidateConfigResponse{
				Valid: false,
				Issues: []notification.ValidationIssue{
					{
						Field:   "webhookKey",
						Code:    "invalid_secret",
						Message: notification.SanitizeMessage(err.Error(), req.Secrets),
					},
				},
			}, nil
		}
	}
	return notification.ValidateConfigResponse{Valid: true}, nil
}

func (w *wecomWorker) TestSend(ctx context.Context, req notification.TestSendRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid WeCom configuration JSON",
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

func (w *wecomWorker) Deliver(ctx context.Context, req notification.DeliverRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid WeCom configuration JSON",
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
		WebhookKey: m["webhookKey"],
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

func classifyWeComField(errMsg string) string {
	low := strings.ToLower(errMsg)
	switch {
	case strings.Contains(low, "webhookkey"):
		return "webhookKey"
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
		fmt.Fprintln(os.Stderr, "wecom notification worker failed")
		os.Exit(1)
	}
}
