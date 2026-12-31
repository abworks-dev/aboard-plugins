package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/egress"
)

const (
	maxAdapterFrameBytes    = 4 << 20
	maxWebhookResponseBytes = 1 << 20
	maxAPIResponseBytes     = 2 << 20
	maxPayloadBytes         = 1 << 20
	defaultListLimit        = 20
	maxListLimit            = 50
)

type n8nConfig struct {
	BaseURL           string `json:"baseUrl"`
	AllowLoopbackHTTP bool   `json:"allowLoopbackHttp,omitempty"`
}

type n8nProvider struct {
	lookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	dialRaw     func(ctx context.Context, network, pinnedAddress string) (net.Conn, error)
	now         func() time.Time
}

var (
	_ wp.Provider          = (*n8nProvider)(nil)
	_ wp.WorkflowLister    = (*n8nProvider)(nil)
	_ wp.WorkflowGetter    = (*n8nProvider)(nil)
	_ wp.InputSchemaGetter = (*n8nProvider)(nil)
	_ wp.RunGetter         = (*n8nProvider)(nil)
	_ wp.RunLister         = (*n8nProvider)(nil)
	_ wp.RunCanceler       = (*n8nProvider)(nil)
)

func newN8nProvider() *n8nProvider {
	return &n8nProvider{now: time.Now}
}

func (p *n8nProvider) nowUTC() time.Time {
	if p != nil && p.now != nil {
		return p.now().UTC()
	}
	return time.Now().UTC()
}

func (p *n8nProvider) Describe() wp.ProviderDescriptor {
	return wp.ProviderDescriptor{
		Contract:     wp.Contract,
		ProviderType: "n8n",
		DisplayName:  "n8n 工作流",
		Description:  "浏览 n8n 工作流与执行历史，检查发布版本与 Webhook 触发地址，安全发起异步触发、查询脱敏结果并取消活动执行。",
		TopologyMode: wp.TopologyMultiFlow,
		Capabilities: []wp.Capability{
			wp.CapabilityListWorkflows,
			wp.CapabilityGetWorkflow,
			wp.CapabilityInputSchema,
			wp.CapabilityGetRun,
			wp.CapabilityListRuns,
			wp.CapabilityCancelRun,
			wp.CapabilityVersionPin,
			wp.CapabilityIdempotencyKey,
		},
		DispatchModes: []wp.DispatchMode{
			wp.DispatchAsync,
		},
		ConnectionConfigSchema: wp.OptionsSchema{
			Type: "object",
			Properties: map[string]wp.OptionProperty{
				"baseUrl": {
					Type:        "string",
					Title:       "n8n 服务地址",
					Description: "n8n 根地址或部署前缀（不含 /api/v1 后缀）。",
					Placeholder: "https://n8n.example.com",
					MaxLength:   2048,
					UIWidget:    wp.WidgetURL,
					Order:       1,
				},
				"allowLoopbackHttp": {
					Type:        "boolean",
					Title:       "允许本地回环 HTTP",
					Description: "仅用于本机自托管或本地测试，开启后允许访问字面回环地址。",
					Default:     false,
					UIWidget:    wp.WidgetSwitch,
					Order:       2,
				},
			},
			Required:             []string{"baseUrl"},
			AdditionalProperties: false,
		},
		SecretFields: []wp.FieldSpec{
			{
				Key:         "apiKey",
				Label:       "n8n API Key",
				Type:        "secret",
				Required:    true,
				UIWidget:    wp.WidgetPassword,
				Placeholder: "请输入 n8n API 密钥",
				Description: "仅用于调用 /api/v1 接口，通过 X-N8N-API-KEY 发送，须与 Webhook 密钥不同。",
			},
			{
				Key:         "webhookKey",
				Label:       "Webhook 鉴权密钥",
				Type:        "secret",
				Required:    false,
				UIWidget:    wp.WidgetPassword,
				Placeholder: "请输入独立 Webhook 密钥（非本地回环触发必填）",
				Description: "仅用于调用生产 Webhook，通过 X-Aboard-Webhook-Key 发送，须与 API Key 不同。",
			},
		},
		ListWorkflowFilters: []wp.FilterSpec{
			{
				Key:         "name",
				Label:       "工作流名称",
				Type:        "string",
				UIWidget:    wp.WidgetInput,
				Placeholder: "按名称筛选",
			},
			{
				Key:      "active",
				Label:    "启用状态",
				Type:     "enum",
				UIWidget: wp.WidgetSelect,
				Options:  []string{"true", "false"},
				OptionLabels: map[string]string{
					"true":  "已启用",
					"false": "未启用",
				},
			},
		},
		ListRunFilters: []wp.FilterSpec{
			{
				Key:         "workflowRef",
				Label:       "所属工作流",
				Type:        "string",
				UIWidget:    wp.WidgetInput,
				Placeholder: "按工作流编号筛选",
			},
			{
				Key:      "status",
				Label:    "执行状态",
				Type:     "enum",
				UIWidget: wp.WidgetSelect,
				Options:  []string{"queued", "running", "waiting_input", "succeeded", "failed", "canceled", "unknown"},
				OptionLabels: map[string]string{
					"queued":        "排队中",
					"running":       "运行中",
					"waiting_input": "等待人工处理",
					"succeeded":     "已完成",
					"failed":        "已失败",
					"canceled":      "已取消",
					"unknown":       "状态未知",
				},
			},
		},
	}
}

func (p *n8nProvider) ValidateConnection(_ context.Context, req wp.ValidateConnectionRequest) (wp.ValidateConnectionResult, error) {
	var cfg n8nConfig
	if err := wp.DecodeStrictWithLimit(req.Config, &cfg, maxAdapterFrameBytes); err != nil {
		return wp.ValidateConnectionResult{
			Valid: false,
			Issues: []wp.ValidationIssue{
				{
					Field:   "config",
					Code:    "invalid_format",
					Message: "连接配置格式无效，请检查字段类型与必填项。",
				},
			},
		}, nil
	}

	var issues []wp.ValidationIssue
	var warnings []string

	isLoopback := false
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		issues = append(issues, wp.ValidationIssue{
			Field:   "baseUrl",
			Code:    "required",
			Message: "必须填写 n8n 服务地址。",
		})
	} else {
		u, loop, err := egress.ParseEndpointURL(baseURL, cfg.AllowLoopbackHTTP)
		isLoopback = loop
		switch {
		case errors.Is(err, egress.ErrSSRFBlocked):
			issues = append(issues, wp.ValidationIssue{
				Field:   "baseUrl",
				Code:    "blocked_endpoint",
				Message: "目标地址受安全出网策略限制，请使用公网 HTTPS 地址或显式开启本地回环选项。",
			})
		case err != nil:
			issues = append(issues, wp.ValidationIssue{
				Field:   "baseUrl",
				Code:    "invalid_url",
				Message: "n8n 服务地址格式无效，须为不含查询串的 HTTPS 根地址或部署前缀。",
			})
		case hasAPIV1Suffix(u.Path):
			issues = append(issues, wp.ValidationIssue{
				Field:   "baseUrl",
				Code:    "unexpected_api_suffix",
				Message: "n8n 服务地址请填写根地址或部署前缀，不要包含 /api/v1 后缀。",
			})
		}
	}

	apiKey, hasRawAPIKey := req.Secrets["apiKey"]
	if !req.HasSecret("apiKey") {
		issues = append(issues, wp.ValidationIssue{
			Field:   "apiKey",
			Code:    "required",
			Message: "必须配置 n8n API Key。",
		})
	} else if hasRawAPIKey && !validSecretValue(apiKey) {
		issues = append(issues, wp.ValidationIssue{
			Field:   "apiKey",
			Code:    "invalid_secret",
			Message: "n8n API Key 不能为空白或包含换行与控制字符，且长度不得超过 4096 字节。",
		})
	}

	webhookKey, hasRawWebhookKey := req.Secrets["webhookKey"]
	if hasRawWebhookKey && webhookKey != "" {
		if !validSecretValue(webhookKey) {
			issues = append(issues, wp.ValidationIssue{
				Field:   "webhookKey",
				Code:    "invalid_secret",
				Message: "Webhook 鉴权密钥不能为空白或包含换行与控制字符，且长度不得超过 4096 字节。",
			})
		} else if hasRawAPIKey && apiKey != "" && apiKey == webhookKey {
			issues = append(issues, wp.ValidationIssue{
				Field:   "webhookKey",
				Code:    "duplicate_secret",
				Message: "Webhook 鉴权密钥必须与 n8n API Key 不同，确保接口与触发凭据隔离。",
			})
		}
	}

	if !isLoopback && !req.HasSecret("webhookKey") {
		warnings = append(warnings, "未配置独立的 webhookKey：只读浏览可用，但触发公网生产 Webhook 前必须补充该密钥。")
	}

	if len(issues) > 0 {
		return wp.ValidateConnectionResult{Valid: false, Issues: issues, Warnings: warnings}, nil
	}
	return wp.ValidateConnectionResult{Valid: true, Warnings: warnings}, nil
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	if err := wp.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, newN8nProvider(), wp.ServeOptions{
		MaxFrameBytes: maxAdapterFrameBytes,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "n8n workflow provider worker failed")
		os.Exit(1)
	}
}

func hasAPIV1Suffix(path string) bool {
	low := strings.ToLower(strings.TrimRight(path, "/"))
	return low == "/api/v1" || strings.HasSuffix(low, "/api/v1") || strings.Contains(low, "/api/v1/")
}

func validSecretValue(s string) bool {
	return s != "" && strings.TrimSpace(s) != "" && len(s) <= 4096 &&
		utf8.ValidString(s) && !strings.ContainsAny(s, "\r\n\x00")
}

func sanitizeSingleLine(s string, maxBytes int) string {
	if maxBytes <= 0 || s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	b.Grow(min(len(s), maxBytes))
	lastSpace := false
	for _, r := range s {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			if r == '\n' || r == '\r' || r == '\t' {
				r = ' '
			} else {
				continue
			}
		}
		if unicode.IsSpace(r) {
			if b.Len() == 0 || lastSpace {
				continue
			}
			lastSpace = true
			r = ' '
		} else {
			lastSpace = false
		}
		if b.Len()+utf8.RuneLen(r) > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func normalizeRFC3339(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 64 {
		return ""
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func computeDurationMS(startedAt, stoppedAt string) int64 {
	if startedAt == "" || stoppedAt == "" {
		return 0
	}
	t1, err1 := time.Parse(time.RFC3339Nano, startedAt)
	t2, err2 := time.Parse(time.RFC3339Nano, stoppedAt)
	if err1 != nil || err2 != nil || t2.Before(t1) {
		return 0
	}
	return t2.Sub(t1).Milliseconds()
}
