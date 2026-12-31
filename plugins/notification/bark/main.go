package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/abworks-dev/aboard-host/pluginsdk/notification"
	"github.com/abworks-dev/aboard-plugins/plugins/notification/bark/channel"
)

type barkWorker struct {
	client *channel.Client
}

func newWorker() *barkWorker {
	return &barkWorker{client: channel.NewClient()}
}

func (w *barkWorker) Describe() notification.DescribeResponse {
	return notification.DescribeResponse{
		Contract:    notification.Contract,
		ChannelType: "bark",
		DisplayName: "Bark iOS 推送",
		Scope:       notification.ScopeBoth,
		Capabilities: []notification.Capability{
			notification.CapabilityValidateConfig,
			notification.CapabilityTestSend,
			notification.CapabilityDeliver,
		},
		ConfigFields: []notification.FieldSpec{
			{
				Key:         "serverUrl",
				Label:       "Bark 服务器地址",
				Type:        "url",
				Required:    false,
				Placeholder: channel.DefaultServerURL,
				Description: "默认 https://api.day.app，支持自建 HTTPS Bark 服务器（请勿在地址中附带设备密钥）。",
			},
			{
				Key:         "group",
				Label:       "推送分组名称",
				Type:        "string",
				Required:    false,
				Placeholder: channel.DefaultGroup,
				Description: "在 Bark 通知历史中对消息进行分组展示，默认 Aboard。",
			},
			{
				Key:         "sound",
				Label:       "提示音（可选）",
				Type:        "string",
				Required:    false,
				Placeholder: "minuet",
				Description: "Bark 内置提示音名称（如 alarm、bell、minuet）。",
			},
			{
				Key:         "level",
				Label:       "提醒中断级别",
				Type:        "enum",
				Required:    false,
				Options:     []string{channel.LevelAuto, channel.LevelActive, channel.LevelTimeSensitive, channel.LevelPassive, channel.LevelCritical},
				Description: "默认 auto 按严重级别自动映射（严重事件映射为 timeSensitive 时效性通知）。",
			},
			{
				Key:         "icon",
				Label:       "自定义图标地址（可选）",
				Type:        "url",
				Required:    false,
				Placeholder: "https://example.com/icon.png",
				Description: "可选 HTTPS 图标链接。",
			},
			{
				Key:         "isArchive",
				Label:       "自动保存至历史记录",
				Type:        "boolean",
				Required:    false,
				Description: "开启后在 Bark 客户端自动归档该推送消息。",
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
				Key:         "deviceKey",
				Label:       "设备密钥（Device Key）",
				Type:        "string",
				Required:    true,
				Description: "Bark 客户端分配的设备推送密钥，由本机服务加密保管，不写入明文配置或错误日志。",
			},
		},
		RedactionLevels: []notification.RedactionLevel{
			notification.RedactionMinimal,
			notification.RedactionStandard,
			notification.RedactionFull,
		},
	}
}

func (w *barkWorker) ValidateConfig(_ context.Context, req notification.ValidateConfigRequest) (notification.ValidateConfigResponse, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "config", Code: "invalid_config", Message: "invalid Bark configuration JSON"},
			},
		}, nil
	}
	if err := channel.Validate(cfg); err != nil {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{
					Field:   classifyBarkField(err.Error()),
					Code:    "invalid_value",
					Message: notification.SanitizeMessage(err.Error(), req.Secrets),
				},
			},
		}, nil
	}
	if !req.HasSecret("deviceKey") {
		return notification.ValidateConfigResponse{
			Valid: false,
			Issues: []notification.ValidationIssue{
				{Field: "deviceKey", Code: "missing_secret", Message: "deviceKey secret is required"},
			},
		}, nil
	}
	if len(req.Secrets) > 0 {
		if err := channel.ValidateSecrets(extractSecrets(req.Secrets), false); err != nil {
			return notification.ValidateConfigResponse{
				Valid: false,
				Issues: []notification.ValidationIssue{
					{
						Field:   "deviceKey",
						Code:    "invalid_secret",
						Message: notification.SanitizeMessage(err.Error(), req.Secrets),
					},
				},
			}, nil
		}
	}
	return notification.ValidateConfigResponse{Valid: true}, nil
}

func (w *barkWorker) TestSend(ctx context.Context, req notification.TestSendRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid Bark configuration JSON",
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

func (w *barkWorker) Deliver(ctx context.Context, req notification.DeliverRequest) (notification.DeliveryReceipt, error) {
	var cfg channel.Config
	if err := notification.DecodeStrict(req.Config, &cfg); err != nil {
		return notification.DeliveryReceipt{
			Status:       notification.StatusRejected,
			ErrorCode:    "invalid_config",
			ErrorMessage: "invalid Bark configuration JSON",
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
		DeviceKey: m["deviceKey"],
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

func classifyBarkField(errMsg string) string {
	low := strings.ToLower(errMsg)
	switch {
	case strings.Contains(low, "icon"):
		return "icon"
	case strings.Contains(low, "serverurl"), strings.Contains(low, "https"), strings.Contains(low, "private"), strings.Contains(low, "host"):
		return "serverUrl"
	case strings.Contains(low, "devicekey"):
		return "deviceKey"
	case strings.Contains(low, "group"):
		return "group"
	case strings.Contains(low, "sound"):
		return "sound"
	case strings.Contains(low, "level"):
		return "level"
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
		fmt.Fprintln(os.Stderr, "bark notification worker failed")
		os.Exit(1)
	}
}
