package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/abworks-dev/aboard-host/pluginsdk/notification"
	"github.com/abworks-dev/aboard-plugins/plugins/notification/email/channel"
)

type emailWorker struct {
	client *channel.Client
}

func newWorker() *emailWorker {
	return &emailWorker{client: channel.NewClient()}
}

func (w *emailWorker) Describe() notification.DescribeResponse {
	return notification.DescribeResponse{
		Contract:    notification.Contract,
		ChannelType: "email",
		DisplayName: "SMTP 邮件通知",
		Scope:       notification.ScopeBoth,
		Capabilities: []notification.Capability{
			notification.CapabilityValidateConfig,
			notification.CapabilityTestSend,
			notification.CapabilityDeliver,
		},
		ConfigFields: []notification.FieldSpec{
			{
				Key:         "host",
				Label:       "SMTP 服务器地址",
				Type:        "string",
				Required:    true,
				Placeholder: "smtp.example.com",
			},
			{
				Key:         "port",
				Label:       "SMTP 端口",
				Type:        "integer",
				Required:    false,
				Placeholder: "587",
				Description: "常用 587（STARTTLS）或 465（隐式 TLS）。",
			},
			{
				Key:         "tlsMode",
				Label:       "TLS 加密模式",
				Type:        "enum",
				Required:    false,
				Options:     []string{channel.TLSModeStartTLS, channel.TLSModeImplicit, channel.TLSModeNone},
				Description: "默认 starttls；465 端口自动使用 implicit。",
			},
			{
				Key:         "authMode",
				Label:       "认证方式",
				Type:        "enum",
				Required:    false,
				Options:     []string{channel.AuthModePlain, channel.AuthModeLogin, channel.AuthModeNone},
			},
			{
				Key:         "username",
				Label:       "SMTP 用户名",
				Type:        "string",
				Required:    false,
				Placeholder: "notify@example.com",
			},
			{
				Key:         "from",
				Label:       "发件人邮箱",
				Type:        "email",
				Required:    true,
				Placeholder: "notify@example.com",
			},
			{
				Key:         "fromName",
				Label:       "发件人显示名",
				Type:        "string",
				Required:    false,
				Placeholder: "Aboard 通知中心",
			},
			{
				Key:         "subjectPrefix",
				Label:       "主题前缀",
				Type:        "string",
				Required:    false,
				Placeholder: "[Aboard]",
			},
		},
		SecretFields: []notification.FieldSpec{
			{
				Key:         "password",
				Label:       "SMTP 密码 / 授权码",
				Type:        "string",
				Required:    false,
				Description: "当认证方式为 plain 或 login 时必填，由 Host 安全托管。",
			},
		},
		RedactionLevels: []notification.RedactionLevel{
			notification.RedactionMinimal,
			notification.RedactionStandard,
			notification.RedactionFull,
		},
	}
}

func (w *emailWorker) ValidateConfig(_ context.Context, req notification.ValidateConfigRequest) (notification.ValidateConfigResponse, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "config", Code: "invalid_config", Message: "invalid SMTP email configuration JSON"},
			},
		}, nil
	}
	if err := channel.Validate(cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{
					Field:   classifyEmailField(err.Error()),
					Code:    "invalid_value",
					Message: notification.SanitizeMessage(err.Error(), req.Secrets),
				},
			},
		}, nil
	}
	norm := cfg.Normalize()
	if (norm.AuthMode == channel.AuthModePlain || norm.AuthMode == channel.AuthModeLogin) && !req.HasSecret("password") {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "password", Code: "missing_secret", Message: "SMTP password secret is required when authMode is plain or login"},
			},
		}, nil
	}
	var warnings []string
	if norm.TLSMode == channel.TLSModeNone {
		warnings = append(warnings, "当前已关闭 TLS 加密，仅建议在受控本地测试环境使用。")
	}
	return notification.ValidateConfigResponse{Valid: true, Warnings: warnings}, nil
}

func (w *emailWorker) TestSend(ctx context.Context, req notification.TestSendRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid SMTP email configuration JSON",
		}, nil
	}
	secrets := channel.Secrets{Password: req.Secrets["password"]}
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

func (w *emailWorker) Deliver(ctx context.Context, req notification.DeliverRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid SMTP email configuration JSON",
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
	return toSDKReceipt(w.client.Deliver(ctx, cfg, channel.Secrets{Password: req.Secrets["password"]}, msg), req.Secrets), nil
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

func classifyEmailField(errMsg string) string {
	low := strings.ToLower(errMsg)
	switch {
	case strings.Contains(low, "host"):
		return "host"
	case strings.Contains(low, "port"):
		return "port"
	case strings.Contains(low, "tlsmode"), strings.Contains(low, "allowinsecureplain"):
		return "tlsMode"
	case strings.Contains(low, "authmode"):
		return "authMode"
	case strings.Contains(low, "username"):
		return "username"
	case strings.Contains(low, "fromname"):
		return "fromName"
	case strings.Contains(low, "from"):
		return "from"
	case strings.Contains(low, "cc["):
		return "cc"
	case strings.Contains(low, "to["), strings.Contains(low, "recipient"):
		return "to"
	case strings.Contains(low, "subjectprefix"):
		return "subjectPrefix"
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
		fmt.Fprintln(os.Stderr, "email notification worker failed")
		os.Exit(1)
	}
}
