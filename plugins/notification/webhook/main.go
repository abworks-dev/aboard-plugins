package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/abworks-dev/aboard-host/pluginsdk/notification"
	"github.com/abworks-dev/aboard-plugins/plugins/notification/webhook/channel"
)

type webhookWorker struct {
	client *channel.Client
}

func newWorker() *webhookWorker {
	return &webhookWorker{client: channel.NewClient()}
}

func (w *webhookWorker) Describe() notification.DescribeResponse {
	return notification.DescribeResponse{
		Contract:    notification.Contract,
		ChannelType: "webhook",
		DisplayName: "通用 JSON Webhook",
		Scope:       notification.ScopeBoth,
		Capabilities: []notification.Capability{
			notification.CapabilityValidateConfig,
			notification.CapabilityTestSend,
			notification.CapabilityDeliver,
		},
		ConfigFields: []notification.FieldSpec{
			{
				Key:         "url",
				Label:       "Webhook URL",
				Type:        "url",
				Required:    true,
				Placeholder: "https://hooks.example.com/aboard",
				Description: "接收 JSON 通知的 HTTPS 端点地址（禁止内嵌账号密码）。",
			},
			{
				Key:         "method",
				Label:       "HTTP 方法",
				Type:        "enum",
				Required:    false,
				Options:     []string{"POST", "PUT", "PATCH"},
				Description: "默认使用 POST。",
			},
			{
				Key:         "timeoutSeconds",
				Label:       "请求超时（秒）",
				Type:        "integer",
				Required:    false,
				Placeholder: "10",
				Description: "允许范围 1..60 秒，默认 10 秒。",
			},
		},
		SecretFields: []notification.FieldSpec{
			{
				Key:         "signingSecret",
				Label:       "HMAC-SHA256 签名密钥",
				Type:        "string",
				Required:    false,
				Description: "配置后将附带 X-Aboard-Timestamp 与 X-Aboard-Signature-256 签名头。",
			},
			{
				Key:         "bearerToken",
				Label:       "Bearer Token",
				Type:        "string",
				Required:    false,
				Description: "可选鉴权令牌，自动注入 Authorization: Bearer 头。",
			},
		},
		RedactionLevels: []notification.RedactionLevel{
			notification.RedactionMinimal,
			notification.RedactionStandard,
			notification.RedactionFull,
		},
	}
}

func (w *webhookWorker) ValidateConfig(_ context.Context, req notification.ValidateConfigRequest) (notification.ValidateConfigResponse, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{
					Field:   "config",
					Code:    "invalid_config",
					Message: notification.SanitizeMessage("invalid webhook configuration JSON", req.Secrets),
				},
			},
		}, nil
	}
	if err := channel.Validate(cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{
					Field:   classifyWebhookField(err.Error()),
					Code:    "invalid_value",
					Message: notification.SanitizeMessage(err.Error(), req.Secrets),
				},
			},
		}, nil
	}
	var warnings []string
	if !req.HasSecret("signingSecret") {
		warnings = append(warnings, "未配置 signingSecret，建议启用 HMAC-SHA256 签名以防止伪造请求。")
	}
	return notification.ValidateConfigResponse{
		Valid:    true,
		Warnings: warnings,
	}, nil
}

func (w *webhookWorker) TestSend(ctx context.Context, req notification.TestSendRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid webhook configuration JSON",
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

func (w *webhookWorker) Deliver(ctx context.Context, req notification.DeliverRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid webhook configuration JSON",
		}, nil
	}
	var extra map[string]any
	if len(req.Extra) > 0 {
		extra = make(map[string]any, len(req.Extra))
		for k, v := range req.Extra {
			extra[k] = v
		}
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
		Extra:          extra,
	}
	return toSDKReceipt(w.client.Deliver(ctx, cfg, extractSecrets(req.Secrets), msg), req.Secrets), nil
}

func extractSecrets(m map[string]string) channel.Secrets {
	sec := channel.Secrets{
		SigningSecret: m["signingSecret"],
		BearerToken:   m["bearerToken"],
	}
	if sec.SigningSecret == "" {
		sec.SigningSecret = m["secret"]
	}
	if sec.BearerToken == "" {
		sec.BearerToken = m["authToken"]
	}
	return sec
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

func classifyWebhookField(errMsg string) string {
	low := strings.ToLower(errMsg)
	switch {
	case strings.Contains(low, "url"), strings.Contains(low, "https"), strings.Contains(low, "private"), strings.Contains(low, "host"):
		return "url"
	case strings.Contains(low, "method"):
		return "method"
	case strings.Contains(low, "timeout"):
		return "timeoutSeconds"
	case strings.Contains(low, "header"):
		return "headers"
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
		fmt.Fprintln(os.Stderr, "webhook notification worker failed")
		os.Exit(1)
	}
}
