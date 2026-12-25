package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/abworks-dev/aboard-host/pluginsdk/notification"
	"github.com/abworks-dev/aboard-plugins/plugins/notification/qqbot/channel"
)

type qqBotWorker struct {
	client *channel.Client
}

func newWorker() *qqBotWorker {
	return &qqBotWorker{client: channel.NewClient()}
}

func (w *qqBotWorker) Describe() notification.DescribeResponse {
	return notification.DescribeResponse{
		Contract:    notification.Contract,
		ChannelType: "qqbot",
		DisplayName: "QQ 机器人开放平台",
		Scope:       notification.ScopeBoth,
		Capabilities: []notification.Capability{
			notification.CapabilityValidateConfig,
			notification.CapabilityTestSend,
			notification.CapabilityDeliver,
			notification.CapabilityProbeAuth,
		},
		ConfigFields: []notification.FieldSpec{
			{
				Key:         "appId",
				Label:       "机器人 AppID",
				Type:        "string",
				Required:    true,
				Placeholder: "102000001",
				Description: "QQ 开放平台机器人 AppID。",
			},
			{
				Key:         "targetType",
				Label:       "发送目标类型",
				Type:        "enum",
				Required:    true,
				Options:     []string{channel.TargetGroup, channel.TargetC2C, channel.TargetChannel},
				Description: "支持 QQ 群（group）、单聊（c2c）或 QQ 频道子频道（channel）。",
			},
			{
				Key:         "groupOpenId",
				Label:       "QQ 群 OpenID",
				Type:        "string",
				Required:    false,
				Description: "当目标类型为 group 时必填。",
			},
			{
				Key:         "userOpenId",
				Label:       "用户 OpenID",
				Type:        "string",
				Required:    false,
				Description: "当目标类型为 c2c 时必填。",
			},
			{
				Key:         "channelId",
				Label:       "子频道 ID",
				Type:        "string",
				Required:    false,
				Description: "当目标类型为 channel 时必填。",
			},
			{
				Key:         "msgFormat",
				Label:       "消息格式",
				Type:        "enum",
				Required:    false,
				Options:     []string{channel.MsgFormatText, channel.MsgFormatMarkdown},
				Description: "text（msg_type=0）或 markdown（msg_type=2）。",
			},
			{
				Key:         "apiBaseUrl",
				Label:       "API 基础地址",
				Type:        "url",
				Required:    false,
				Placeholder: channel.DefaultAPIBaseURL,
				Description: "默认 https://api.sgroup.qq.com，沙箱环境可改为 https://sandbox.api.sgroup.qq.com。",
			},
		},
		SecretFields: []notification.FieldSpec{
			{
				Key:         "clientSecret",
				Label:       "机器人 AppSecret",
				Type:        "string",
				Required:    true,
				Description: "由 Host 安全托管的 QQ 机器人 OAuth clientSecret。",
			},
		},
		RedactionLevels: []notification.RedactionLevel{
			notification.RedactionMinimal,
			notification.RedactionStandard,
			notification.RedactionFull,
		},
	}
}

func (w *qqBotWorker) ValidateConfig(_ context.Context, req notification.ValidateConfigRequest) (notification.ValidateConfigResponse, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "config", Code: "invalid_config", Message: "invalid QQ Bot configuration JSON"},
			},
		}, nil
	}
	if err := channel.Validate(cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{
					Field:   classifyQQField(err.Error()),
					Code:    "invalid_value",
					Message: notification.SanitizeMessage(err.Error(), req.Secrets),
				},
			},
		}, nil
	}
	if !req.HasSecret("clientSecret") {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "clientSecret", Code: "missing_secret", Message: "clientSecret secret is required"},
			},
		}, nil
	}
	return notification.ValidateConfigResponse{Valid: true}, nil
}

func (w *qqBotWorker) TestSend(ctx context.Context, req notification.TestSendRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid QQ Bot configuration JSON",
		}, nil
	}
	secrets := channel.Secrets{ClientSecret: req.Secrets["clientSecret"]}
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

func (w *qqBotWorker) Deliver(ctx context.Context, req notification.DeliverRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid QQ Bot configuration JSON",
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
	return toSDKReceipt(w.client.Deliver(ctx, cfg, channel.Secrets{ClientSecret: req.Secrets["clientSecret"]}, msg), req.Secrets), nil
}

func (w *qqBotWorker) ProbeAuth(ctx context.Context, req notification.ProbeAuthRequest) (notification.ProbeAuthResponse, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.ProbeAuthResponse{
			Status:       notification.AuthStatusInvalid,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid QQ Bot configuration JSON",
		}, nil
	}
	res := w.client.ProbeAuth(ctx, cfg, channel.Secrets{ClientSecret: req.Secrets["clientSecret"]})
	if res.Status == "valid" {
		return notification.ProbeAuthResponse{
			Status:       notification.AuthStatusValid,
			AccountLabel: notification.SanitizeMessage(res.AccountLabel, req.Secrets),
			ExpiresAt:    res.ExpiresAt,
		}, nil
	}
	code := res.ErrorCode
	if code == "" {
		code = "oauth_failed"
	}
	return notification.ProbeAuthResponse{
		Status:       notification.AuthStatus(res.Status),
		ErrorCode:    code,
		ErrorMessage: notification.SanitizeMessage(res.ErrorMessage, req.Secrets),
	}, nil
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

func classifyQQField(errMsg string) string {
	low := strings.ToLower(errMsg)
	switch {
	case strings.Contains(low, "appid"):
		return "appId"
	case strings.Contains(low, "groupopenid"):
		return "groupOpenId"
	case strings.Contains(low, "useropenid"):
		return "userOpenId"
	case strings.Contains(low, "channelid"):
		return "channelId"
	case strings.Contains(low, "targettype"):
		return "targetType"
	case strings.Contains(low, "authbaseurl"):
		return "authBaseUrl"
	case strings.Contains(low, "apibaseurl"):
		return "apiBaseUrl"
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
		fmt.Fprintln(os.Stderr, "qqbot notification worker failed")
		os.Exit(1)
	}
}
