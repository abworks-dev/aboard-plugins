package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/egress"
)

const (
	maxCozeResponseBytes   = 4 << 20
	maxCozeStreamBytes     = 8 << 20
	maxConfiguredWorkflows = 100
	maxConfiguredJSONBytes = 128 << 10
	maxConfiguredParams    = 64
	defaultRequestTimeout  = 25 * time.Second
)

var (
	safeIDRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	paramKeyRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
)

type cozeProvider struct {
	now         func() time.Time
	lookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	dialRaw     func(ctx context.Context, network, address string) (net.Conn, error)
	timeout     time.Duration
}

func newProvider() *cozeProvider {
	return &cozeProvider{
		now:     func() time.Time { return time.Now().UTC() },
		timeout: defaultRequestTimeout,
	}
}

type cozeConfig struct {
	BaseURL                 string `json:"baseUrl"`
	SpaceID                 string `json:"spaceId,omitempty"`
	ConfiguredWorkflowsJSON string `json:"configuredWorkflowsJson,omitempty"`
	AllowLoopbackHTTP       bool   `json:"allowLoopbackHttp,omitempty"`
}

type configuredParam struct {
	Name        string   `json:"name"`
	Title       string   `json:"title,omitempty"`
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Widget      string   `json:"widget,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Default     any      `json:"default,omitempty"`
}

type configuredWorkflow struct {
	WorkflowID  string            `json:"workflowId"`
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	AppID       string            `json:"appId,omitempty"`
	Version     string            `json:"version,omitempty"`
	Parameters  []configuredParam `json:"parameters,omitempty"`
}

type parsedConfig struct {
	raw        cozeConfig
	baseURL    string
	configured []configuredWorkflow
}

func (p *cozeProvider) Describe() wp.ProviderDescriptor {
	return wp.ProviderDescriptor{
		Contract:     wp.Contract,
		ProviderType: "coze",
		DisplayName:  "Coze Studio",
		Description:  "连接 Coze 开放平台或自托管 Coze Studio 工作流，支持目录发现、参数表单转换、同步/异步/流式运行、历史查询与人工中断恢复。",
		TopologyMode: wp.TopologyMultiFlow,
		Capabilities: []wp.Capability{
			wp.CapabilityListWorkflows,
			wp.CapabilityGetWorkflow,
			wp.CapabilityInputSchema,
			wp.CapabilityGetRun,
			wp.CapabilityListRuns,
			wp.CapabilityStreamingEvents,
			wp.CapabilityResumeInterrupt,
		},
		DispatchModes: []wp.DispatchMode{
			wp.DispatchSync,
			wp.DispatchStream,
			wp.DispatchAsync,
		},
		ConnectionConfigSchema: wp.OptionsSchema{
			Type: "object",
			Properties: map[string]wp.OptionProperty{
				"baseUrl": {
					Type:        "string",
					Title:       "服务地址",
					Description: "Coze 开放平台（https://api.coze.cn 或 https://api.coze.com）或自托管 Coze Studio 基础地址。",
					Placeholder: "https://api.coze.cn",
					UIWidget:    wp.WidgetURL,
					MaxLength:   2048,
					Order:       1,
				},
				"spaceId": {
					Type:        "string",
					Title:       "Coze 空间 ID",
					Description: "用于拉取远端工作流列表；若访问令牌无列表权限，可留空并填写下方预设工作流清单。",
					Placeholder: "7361000000000000000",
					UIWidget:    wp.WidgetInput,
					MaxLength:   128,
					Order:       2,
				},
				"configuredWorkflowsJson": {
					Type:        "string",
					Title:       "预设工作流清单（可选 JSON）",
					Description: "当令牌未开通工作流列表权限时的回退目录，格式为包含 workflowId、name 与可选 parameters 的 JSON 数组。",
					Placeholder: `[{"workflowId":"7350000000000000001","name":"内容汇总助手"}]`,
					UIWidget:    wp.WidgetJSON,
					MaxLength:   maxConfiguredJSONBytes,
					Order:       3,
				},
				"allowLoopbackHttp": {
					Type:        "boolean",
					Title:       "允许回环 HTTP 地址",
					Description: "仅在连接本机自托管 Coze Studio（127.0.0.1 或 ::1）时启用。",
					Default:     false,
					UIWidget:    wp.WidgetSwitch,
					Order:       4,
				},
			},
			Required:             []string{"baseUrl"},
			AdditionalProperties: false,
		},
		SecretFields: []wp.FieldSpec{
			{
				Key:         "apiToken",
				Label:       "访问令牌（PAT）",
				Type:        "secret",
				Required:    true,
				UIWidget:    wp.WidgetPassword,
				Placeholder: "输入 Coze Personal Access Token",
				Description: "由宿主加密保管，仅在请求时注入 Authorization Bearer 鉴权头。",
			},
		},
		ListWorkflowFilters: []wp.FilterSpec{
			{
				Key:         "query",
				Label:       "关键字",
				Type:        "string",
				UIWidget:    wp.WidgetInput,
				Placeholder: "按工作流名称、说明或 ID 筛选",
			},
			{
				Key:      "publishStatus",
				Label:    "发布状态",
				Type:     "enum",
				UIWidget: wp.WidgetSelect,
				Options:  []string{"all", "published_online", "unpublished_draft"},
				OptionLabels: map[string]string{
					"all":               "全部状态",
					"published_online":  "已发布",
					"unpublished_draft": "未发布草稿",
				},
			},
		},
		ListRunFilters: []wp.FilterSpec{
			{
				Key:         "workflowRef",
				Label:       "工作流 ID",
				Type:        "string",
				UIWidget:    wp.WidgetInput,
				Placeholder: "输入要查询历史的 Coze 工作流 ID",
			},
			{
				Key:      "status",
				Label:    "运行状态",
				Type:     "enum",
				UIWidget: wp.WidgetSelect,
				Options:  []string{"queued", "running", "waiting_input", "succeeded", "failed", "canceled", "unknown"},
				OptionLabels: map[string]string{
					"queued":        "排队中",
					"running":       "运行中",
					"waiting_input": "待人工确认",
					"succeeded":     "已完成",
					"failed":        "失败",
					"canceled":      "已取消",
					"unknown":       "状态未知",
				},
			},
		},
	}
}

func normalizeCozeBaseURL(raw string, allowLoopback bool) (string, error) {
	u, _, err := egress.ParseEndpointURL(strings.TrimSpace(raw), allowLoopback)
	if err != nil {
		return "", err
	}
	trimmedPath := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(trimmedPath, "/v1") {
		u.Path = strings.TrimSuffix(trimmedPath, "/v1")
	} else {
		u.Path = trimmedPath
	}
	return u.String(), nil
}

func parseConfiguredWorkflows(raw string) ([]configuredWorkflow, []wp.ValidationIssue) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if len(trimmed) > maxConfiguredJSONBytes {
		return nil, []wp.ValidationIssue{{
			Field:   "configuredWorkflowsJson",
			Code:    "too_large",
			Message: "预设工作流清单超过 128 KiB 上限。",
		}}
	}
	var items []configuredWorkflow
	if err := wp.DecodeStrictWithLimit([]byte(trimmed), &items, maxConfiguredJSONBytes); err != nil {
		return nil, []wp.ValidationIssue{{
			Field:   "configuredWorkflowsJson",
			Code:    "invalid_json",
			Message: "预设工作流清单必须为合法 JSON 数组且不包含未声明字段。",
		}}
	}
	if len(items) > maxConfiguredWorkflows {
		return nil, []wp.ValidationIssue{{
			Field:   "configuredWorkflowsJson",
			Code:    "too_many_items",
			Message: "预设工作流清单条目数不能超过 100 条。",
		}}
	}
	seenIDs := make(map[string]struct{}, len(items))
	var issues []wp.ValidationIssue
	for i := range items {
		wf := &items[i]
		wf.WorkflowID = strings.TrimSpace(wf.WorkflowID)
		wf.Name = strings.TrimSpace(wf.Name)
		wf.Description = strings.TrimSpace(wf.Description)
		wf.AppID = strings.TrimSpace(wf.AppID)
		wf.Version = strings.TrimSpace(wf.Version)

		if !safeIDRe.MatchString(wf.WorkflowID) {
			issues = append(issues, wp.ValidationIssue{
				Field:   "configuredWorkflowsJson",
				Code:    "invalid_workflow_id",
				Message: "预设工作流条目缺少有效 workflowId。",
			})
			continue
		}
		if _, dup := seenIDs[wf.WorkflowID]; dup {
			issues = append(issues, wp.ValidationIssue{
				Field:   "configuredWorkflowsJson",
				Code:    "duplicate_workflow_id",
				Message: "预设工作流清单包含重复的 workflowId：" + wf.WorkflowID,
			})
			continue
		}
		seenIDs[wf.WorkflowID] = struct{}{}
		if wf.Name == "" || len(wf.Name) > 256 {
			issues = append(issues, wp.ValidationIssue{
				Field:   "configuredWorkflowsJson",
				Code:    "invalid_workflow_name",
				Message: "预设工作流名称不能为空且不能超过 256 字节。",
			})
		}
		if wf.AppID != "" && !safeIDRe.MatchString(wf.AppID) {
			issues = append(issues, wp.ValidationIssue{
				Field:   "configuredWorkflowsJson",
				Code:    "invalid_app_id",
				Message: "预设工作流的 appId 格式无效。",
			})
		}
		if len(wf.Parameters) > maxConfiguredParams {
			issues = append(issues, wp.ValidationIssue{
				Field:   "configuredWorkflowsJson",
				Code:    "too_many_parameters",
				Message: "单个工作流的预设参数不能超过 64 个。",
			})
			continue
		}
		seenParams := make(map[string]struct{}, len(wf.Parameters))
		for _, param := range wf.Parameters {
			if !paramKeyRe.MatchString(param.Name) {
				issues = append(issues, wp.ValidationIssue{
					Field:   "configuredWorkflowsJson",
					Code:    "invalid_parameter_name",
					Message: "预设工作流参数名称格式无效。",
				})
				continue
			}
			low := strings.ToLower(param.Name)
			if _, dup := seenParams[low]; dup {
				issues = append(issues, wp.ValidationIssue{
					Field:   "configuredWorkflowsJson",
					Code:    "duplicate_parameter",
					Message: "预设工作流包含重复的参数名：" + param.Name,
				})
				continue
			}
			seenParams[low] = struct{}{}
			if !isValidCozeParamType(param.Type) {
				issues = append(issues, wp.ValidationIssue{
					Field:   "configuredWorkflowsJson",
					Code:    "invalid_parameter_type",
					Message: "不支持的预设参数类型：" + sanitizeLine(param.Type, nil, 32),
				})
			}
			if param.Widget != "" && !wp.UIWidget(param.Widget).Valid() {
				issues = append(issues, wp.ValidationIssue{
					Field:   "configuredWorkflowsJson",
					Code:    "invalid_widget",
					Message: "不支持的参数控件类型：" + sanitizeLine(param.Widget, nil, 32),
				})
			}
		}
	}
	if len(issues) > wp.MaxValidationIssues {
		issues = issues[:wp.MaxValidationIssues]
	}
	return items, issues
}

func isValidCozeParamType(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "string", "integer", "int", "number", "float", "boolean", "bool",
		"object", "array", "file", "image", "audio", "video", "enum":
		return true
	default:
		return false
	}
}

func parseAndValidateConfig(raw json.RawMessage) (parsedConfig, []wp.ValidationIssue) {
	var cfg cozeConfig
	if err := wp.DecodeStrictWithLimit(raw, &cfg, wp.MaxConfigBytes); err != nil {
		return parsedConfig{}, []wp.ValidationIssue{{
			Field:   "config",
			Code:    "invalid_config",
			Message: "Coze 连接配置 JSON 无效或包含未声明字段。",
		}}
	}
	var issues []wp.ValidationIssue
	baseURL := ""
	if strings.TrimSpace(cfg.BaseURL) == "" {
		issues = append(issues, wp.ValidationIssue{
			Field:   "baseUrl",
			Code:    "required",
			Message: "必须填写 Coze 服务地址（baseUrl）。",
		})
	} else {
		norm, err := normalizeCozeBaseURL(cfg.BaseURL, cfg.AllowLoopbackHTTP)
		if err != nil {
			code := "invalid_url"
			msg := "服务地址必须为合法 HTTPS 地址（本地联调需显式启用回环 HTTP）。"
			if errors.Is(err, egress.ErrSSRFBlocked) {
				code = "ssrf_blocked"
				msg = "目标地址被安全策略拦截，禁止访问内网或保留地址。"
			}
			issues = append(issues, wp.ValidationIssue{
				Field:   "baseUrl",
				Code:    code,
				Message: msg,
			})
		} else {
			baseURL = norm
		}
	}

	cfg.SpaceID = strings.TrimSpace(cfg.SpaceID)
	if cfg.SpaceID != "" && !safeIDRe.MatchString(cfg.SpaceID) {
		issues = append(issues, wp.ValidationIssue{
			Field:   "spaceId",
			Code:    "invalid_space_id",
			Message: "空间 ID 格式无效，仅允许字母、数字、点、下划线和短横线。",
		})
	}

	configured, cfgIssues := parseConfiguredWorkflows(cfg.ConfiguredWorkflowsJSON)
	issues = append(issues, cfgIssues...)
	if len(issues) > wp.MaxValidationIssues {
		issues = issues[:wp.MaxValidationIssues]
	}
	return parsedConfig{
		raw:        cfg,
		baseURL:    baseURL,
		configured: configured,
	}, issues
}

func (p *cozeProvider) ValidateConnection(_ context.Context, req wp.ValidateConnectionRequest) (wp.ValidateConnectionResult, error) {
	parsed, issues := parseAndValidateConfig(req.Config)
	if !req.HasSecret("apiToken") {
		issues = append(issues, wp.ValidationIssue{
			Field:   "apiToken",
			Code:    "required",
			Message: "必须配置 Coze 访问令牌（apiToken）。",
		})
	} else if rawTok, ok := req.Secrets["apiToken"]; ok && rawTok != "" {
		if len(rawTok) > 4096 || strings.IndexFunc(rawTok, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		}) >= 0 {
			issues = append(issues, wp.ValidationIssue{
				Field:   "apiToken",
				Code:    "invalid_secret",
				Message: "访问令牌格式无效，不得包含空白或控制字符。",
			})
		}
	}
	if len(issues) > 0 {
		if len(issues) > wp.MaxValidationIssues {
			issues = issues[:wp.MaxValidationIssues]
		}
		return wp.ValidateConnectionResult{
			Valid:  false,
			Issues: issues,
		}, nil
	}
	var warnings []string
	if parsed.raw.SpaceID == "" && len(parsed.configured) == 0 {
		warnings = append(warnings, "未填写 Coze 空间 ID 或预设工作流清单，建议补充以便浏览远端工作流目录。")
	}
	return wp.ValidateConnectionResult{
		Valid:    true,
		Warnings: warnings,
	}, nil
}

func (p *cozeProvider) newClient(rawCfg json.RawMessage, secrets map[string]string, proxyURL string) (*egress.Client, parsedConfig, string, error) {
	parsed, issues := parseAndValidateConfig(rawCfg)
	if len(issues) > 0 {
		code := wp.CodeInvalidInput
		if issues[0].Code == "ssrf_blocked" {
			code = wp.CodeSSRFBlocked
		}
		return nil, parsedConfig{}, "", wp.NewProviderError(code, issues[0].Message)
	}
	token := strings.TrimSpace(secrets["apiToken"])
	if token == "" {
		return nil, parsedConfig{}, "", wp.NewProviderError(wp.CodeAuthFailed, "缺少 Coze 访问令牌（apiToken）。")
	}
	if strings.IndexFunc(token, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return nil, parsedConfig{}, "", wp.NewProviderError(wp.CodeInvalidInput, "访问令牌包含非法空白或控制字符。")
	}
	timeout := p.timeout
	if timeout <= 0 {
		timeout = defaultRequestTimeout
	}
	client, err := egress.NewClient(egress.Config{
		BaseURL:           parsed.baseURL,
		AllowLoopbackHTTP: parsed.raw.AllowLoopbackHTTP,
		ProxyURL:          proxyURL,
		Timeout:           timeout,
		Secrets:           secrets,
		LookupNetIP:       p.lookupNetIP,
		DialRaw:           p.dialRaw,
	})
	if err != nil {
		if errors.Is(err, egress.ErrSSRFBlocked) {
			return nil, parsedConfig{}, "", wp.NewProviderError(wp.CodeSSRFBlocked, "目标地址被安全策略拦截。")
		}
		return nil, parsedConfig{}, "", wp.NewProviderError(wp.CodeInvalidInput, "无法初始化出站连接。")
	}
	return client, parsed, token, nil
}

func sanitizeLine(s string, secrets map[string]string, maxBytes int) string {
	return wp.SanitizeMessageWithLimit(s, secrets, maxBytes)
}

func sanitizeMultiline(s string, secrets map[string]string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = 4096
	}
	out := s
	if !utf8.ValidString(out) {
		out = strings.ToValidUTF8(out, "")
	}
	for _, secret := range secrets {
		trimmed := strings.TrimSpace(secret)
		if len(trimmed) < 8 {
			continue
		}
		out = strings.ReplaceAll(out, secret, "[REDACTED]")
		if trimmed != secret {
			out = strings.ReplaceAll(out, trimmed, "[REDACTED]")
		}
	}
	out = strings.ReplaceAll(out, "\r\n", "\n")
	out = strings.ReplaceAll(out, "\r", "\n")
	var b strings.Builder
	b.Grow(min(len(out), maxBytes))
	for _, r := range out {
		if r == utf8.RuneError {
			continue
		}
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	res := strings.TrimSpace(b.String())
	if wp.CheckNoSecretLeak(res, secrets) != nil {
		return wp.SanitizeMessageWithLimit(res, secrets, maxBytes)
	}
	return res
}

func safeExternalURL(raw string, secrets map[string]string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > wp.MaxURLBytes || wp.CheckNoSecretLeak(trimmed, secrets) != nil {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return ""
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	return sanitizeLine(trimmed, secrets, wp.MaxURLBytes)
}

func findConfiguredWorkflow(list []configuredWorkflow, ref string) (configuredWorkflow, bool) {
	for _, wf := range list {
		if wf.WorkflowID == ref {
			return wf, true
		}
	}
	return configuredWorkflow{}, false
}
