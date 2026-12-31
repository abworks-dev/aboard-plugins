package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"time"
	"unicode"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/egress"
)

const (
	maxComfyResponseBytes = 4 << 20
	maxTemplatesJSONBytes = 200 << 10
	maxTemplatesCount     = 64
	maxNodesPerGraph      = 256
	maxBindingsPerTpl     = 64
	maxSafeJSONInt        = 9007199254740991 // 2^53 - 1
	defaultComfyTimeout   = 25 * time.Second
	defaultPollInterval   = 400 * time.Millisecond
	defaultSyncPollLimit  = 15 * time.Second
)

var (
	safeIDRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	paramKeyRe      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
	safeFilenameRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._ -]{0,159}$`)
	safeSubfolderRe = regexp.MustCompile(`^[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+){0,7}$`)
	winAbsPathRe    = regexp.MustCompile(`[A-Za-z]:\\[^\s'",;)}\]]+`)
	unixAbsPathRe   = regexp.MustCompile(`/(?:Users|home|root|var|opt|etc|srv|mnt|Volumes|tmp)/[^\s'",;)}\]]+`)
)

type comfyProvider struct {
	now          func() time.Time
	lookupNetIP  func(ctx context.Context, network, host string) ([]netip.Addr, error)
	dialRaw      func(ctx context.Context, network, address string) (net.Conn, error)
	timeout      time.Duration
	pollInterval time.Duration
	syncPollMax  time.Duration
}

func newProvider() *comfyProvider {
	return &comfyProvider{
		now:          func() time.Time { return time.Now().UTC() },
		timeout:      defaultComfyTimeout,
		pollInterval: defaultPollInterval,
		syncPollMax:  defaultSyncPollLimit,
	}
}

type comfyConfig struct {
	BaseURL               string `json:"baseUrl"`
	AllowLoopbackHTTP     bool   `json:"allowLoopbackHttp,omitempty"`
	WorkflowTemplatesJSON string `json:"workflowTemplatesJson"`
}

type comfyNode struct {
	ClassType string         `json:"class_type"`
	Inputs    map[string]any `json:"inputs"`
	Meta      map[string]any `json:"_meta,omitempty"`
}

type paramBinding struct {
	Name        string   `json:"name"`
	Label       string   `json:"label,omitempty"`
	Description string   `json:"description,omitempty"`
	NodeID      string   `json:"nodeId"`
	InputKey    string   `json:"inputKey"`
	Type        string   `json:"type,omitempty"`
	Widget      string   `json:"widget,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Default     any      `json:"default,omitempty"`
	Minimum     *float64 `json:"minimum,omitempty"`
	Maximum     *float64 `json:"maximum,omitempty"`
	Enum        []string `json:"enum,omitempty"`
}

type workflowTemplate struct {
	ID          string               `json:"id"`
	Name        string               `json:"name"`
	Description string               `json:"description,omitempty"`
	Version     string               `json:"version,omitempty"`
	Tags        []string             `json:"tags,omitempty"`
	Graph       map[string]comfyNode `json:"graph"`
	Bindings    []paramBinding       `json:"bindings,omitempty"`
}

type parsedComfyConfig struct {
	raw       comfyConfig
	baseURL   string
	templates []workflowTemplate
}

func (p *comfyProvider) Describe() wp.ProviderDescriptor {
	return wp.ProviderDescriptor{
		Contract:     wp.Contract,
		ProviderType: "comfyui",
		DisplayName:  "ComfyUI",
		Description:  "连接本地或反代部署的 ComfyUI 节点图工作流服务，支持参数动态内省、队列提交与中断、执行历史及生成媒体产出展示。",
		TopologyMode: wp.TopologyGraphTemplate,
		Capabilities: []wp.Capability{
			wp.CapabilityListWorkflows,
			wp.CapabilityGetWorkflow,
			wp.CapabilityInputSchema,
			wp.CapabilityGetRun,
			wp.CapabilityListRuns,
			wp.CapabilityCancelRun,
			wp.CapabilityArtifacts,
			wp.CapabilityUIApp,
		},
		DispatchModes: []wp.DispatchMode{
			wp.DispatchAsync,
			wp.DispatchSync,
		},
		ConnectionConfigSchema: wp.OptionsSchema{
			Type: "object",
			Properties: map[string]wp.OptionProperty{
				"baseUrl": {
					Type:        "string",
					Title:       "ComfyUI 服务地址",
					Description: "ComfyUI API 基础地址，例如本地实例 http://127.0.0.1:8188 或 HTTPS 反代地址。",
					Placeholder: "http://127.0.0.1:8188",
					UIWidget:    wp.WidgetURL,
					MaxLength:   2048,
					Order:       1,
				},
				"allowLoopbackHttp": {
					Type:        "boolean",
					Title:       "允许回环 HTTP 地址",
					Description: "连接本机 127.0.0.1 或 ::1 的明文 ComfyUI 服务时需显式开启。",
					Default:     false,
					UIWidget:    wp.WidgetSwitch,
					Order:       2,
				},
				"workflowTemplatesJson": {
					Type:        "string",
					Title:       "工作流模板声明（JSON）",
					Description: "声明 API 格式的 ComfyUI 节点图模板数组，每个模板包含 id、name、graph 与暴露的 bindings 参数绑定。",
					Placeholder: `[{"id":"txt2img","name":"文生图模板","graph":{...},"bindings":[...]}]`,
					UIWidget:    wp.WidgetJSON,
					MaxLength:   maxTemplatesJSONBytes,
					Order:       3,
				},
			},
			Required:             []string{"baseUrl", "workflowTemplatesJson"},
			AdditionalProperties: false,
		},
		SecretFields: []wp.FieldSpec{
			{
				Key:         "authToken",
				Label:       "反向代理访问令牌（可选）",
				Type:        "secret",
				Required:    false,
				UIWidget:    wp.WidgetPassword,
				Placeholder: "可选：反代 Bearer 访问令牌",
				Description: "若 ComfyUI 部署在鉴权反代之后，由宿主加密保管并在出站请求中附加 Bearer 鉴权头。",
			},
		},
		ListWorkflowFilters: []wp.FilterSpec{
			{
				Key:         "query",
				Label:       "关键字",
				Type:        "string",
				UIWidget:    wp.WidgetInput,
				Placeholder: "按模板名称、标签或 ID 筛选",
			},
		},
		ListRunFilters: []wp.FilterSpec{
			{
				Key:         "workflowRef",
				Label:       "模板 ID",
				Type:        "string",
				UIWidget:    wp.WidgetInput,
				Placeholder: "按关联模板标识筛选",
			},
			{
				Key:      "status",
				Label:    "任务状态",
				Type:     "enum",
				UIWidget: wp.WidgetSelect,
				Options:  []string{"queued", "running", "succeeded", "failed", "canceled", "unknown"},
				OptionLabels: map[string]string{
					"queued":    "排队中",
					"running":   "运行中",
					"succeeded": "已完成",
					"failed":    "失败",
					"canceled":  "已取消",
					"unknown":   "状态未知",
				},
			},
		},
	}
}

func isNodeLinkValue(v any) (string, bool) {
	arr, ok := v.([]any)
	if !ok || len(arr) != 2 {
		return "", false
	}
	targetID, okStr := arr[0].(string)
	if !okStr || strings.TrimSpace(targetID) == "" {
		return "", false
	}
	switch slot := arr[1].(type) {
	case json.Number:
		iv, err := slot.Int64()
		return targetID, err == nil && iv >= 0
	case float64:
		return targetID, !math.IsNaN(slot) && !math.IsInf(slot, 0) && math.Trunc(slot) == slot && slot >= 0
	case int:
		return targetID, slot >= 0
	case int64:
		return targetID, slot >= 0
	default:
		return "", false
	}
}

func parseWorkflowTemplates(raw string) ([]workflowTemplate, []wp.ValidationIssue) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, []wp.ValidationIssue{{
			Field:   "workflowTemplatesJson",
			Code:    "required",
			Message: "必须提供至少一个 ComfyUI 工作流模板（workflowTemplatesJson）。",
		}}
	}
	if len(trimmed) > maxTemplatesJSONBytes {
		return nil, []wp.ValidationIssue{{
			Field:   "workflowTemplatesJson",
			Code:    "too_large",
			Message: "工作流模板声明超过 200 KiB 上限。",
		}}
	}
	var templates []workflowTemplate
	if err := wp.DecodeStrictWithLimit([]byte(trimmed), &templates, maxTemplatesJSONBytes); err != nil {
		return nil, []wp.ValidationIssue{{
			Field:   "workflowTemplatesJson",
			Code:    "invalid_json",
			Message: "工作流模板必须为合法 JSON 数组且不包含未声明字段。",
		}}
	}
	if len(templates) == 0 {
		return nil, []wp.ValidationIssue{{
			Field:   "workflowTemplatesJson",
			Code:    "empty_templates",
			Message: "工作流模板数组不能为空。",
		}}
	}
	if len(templates) > maxTemplatesCount {
		return nil, []wp.ValidationIssue{{
			Field:   "workflowTemplatesJson",
			Code:    "too_many_templates",
			Message: "单个连接最多声明 64 个 ComfyUI 模板。",
		}}
	}

	var issues []wp.ValidationIssue
	seenIDs := make(map[string]struct{}, len(templates))
	for i := range templates {
		tpl := &templates[i]
		tpl.ID = strings.TrimSpace(tpl.ID)
		tpl.Name = strings.TrimSpace(tpl.Name)
		tpl.Description = strings.TrimSpace(tpl.Description)
		tpl.Version = strings.TrimSpace(tpl.Version)

		if !safeIDRe.MatchString(tpl.ID) {
			issues = append(issues, wp.ValidationIssue{
				Field:   "workflowTemplatesJson",
				Code:    "invalid_template_id",
				Message: "模板条目缺少合法 id（仅允许字母、数字、点、下划线和短横线）。",
			})
			continue
		}
		if _, dup := seenIDs[tpl.ID]; dup {
			issues = append(issues, wp.ValidationIssue{
				Field:   "workflowTemplatesJson",
				Code:    "duplicate_template_id",
				Message: "存在重复的模板 id：" + tpl.ID,
			})
			continue
		}
		seenIDs[tpl.ID] = struct{}{}
		if tpl.Name == "" || len(tpl.Name) > 256 {
			issues = append(issues, wp.ValidationIssue{
				Field:   "workflowTemplatesJson",
				Code:    "invalid_template_name",
				Message: "模板 " + tpl.ID + " 缺少合法名称。",
			})
		}
		if len(tpl.Graph) == 0 || len(tpl.Graph) > maxNodesPerGraph {
			issues = append(issues, wp.ValidationIssue{
				Field:   "workflowTemplatesJson",
				Code:    "invalid_graph",
				Message: "模板 " + tpl.ID + " 的节点图必须包含 1..256 个节点。",
			})
			continue
		}

		// Validate every node and every node-to-node link in the API-format graph.
		for nodeID, node := range tpl.Graph {
			if strings.TrimSpace(nodeID) == "" || len(nodeID) > 64 {
				issues = append(issues, wp.ValidationIssue{
					Field:   "workflowTemplatesJson",
					Code:    "invalid_node_id",
					Message: "模板 " + tpl.ID + " 存在无效节点 ID。",
				})
				continue
			}
			if strings.TrimSpace(node.ClassType) == "" || len(node.ClassType) > 128 {
				issues = append(issues, wp.ValidationIssue{
					Field:   "workflowTemplatesJson",
					Code:    "missing_class_type",
					Message: "模板 " + tpl.ID + " 节点 " + nodeID + " 缺少有效的 class_type。",
				})
			}
			if node.Inputs == nil {
				issues = append(issues, wp.ValidationIssue{
					Field:   "workflowTemplatesJson",
					Code:    "missing_node_inputs",
					Message: "模板 " + tpl.ID + " 节点 " + nodeID + " 缺少 inputs 对象。",
				})
				continue
			}
			for inputKey, val := range node.Inputs {
				if targetNode, isLink := isNodeLinkValue(val); isLink {
					if _, exists := tpl.Graph[targetNode]; !exists {
						issues = append(issues, wp.ValidationIssue{
							Field:   "workflowTemplatesJson",
							Code:    "dangling_node_link",
							Message: "模板 " + tpl.ID + " 节点 " + nodeID + "." + sanitizeLine(inputKey, nil, 64) + " 引用了不存在的上游节点 " + sanitizeLine(targetNode, nil, 64) + "。",
						})
					}
				}
			}
		}

		if len(tpl.Bindings) > maxBindingsPerTpl {
			issues = append(issues, wp.ValidationIssue{
				Field:   "workflowTemplatesJson",
				Code:    "too_many_bindings",
				Message: "模板 " + tpl.ID + " 暴露的参数绑定不能超过 64 个。",
			})
			continue
		}
		seenBindings := make(map[string]struct{}, len(tpl.Bindings))
		for _, b := range tpl.Bindings {
			if !paramKeyRe.MatchString(b.Name) {
				issues = append(issues, wp.ValidationIssue{
					Field:   "workflowTemplatesJson",
					Code:    "invalid_binding_name",
					Message: "模板 " + tpl.ID + " 存在无效参数名。",
				})
				continue
			}
			low := strings.ToLower(b.Name)
			if _, dup := seenBindings[low]; dup {
				issues = append(issues, wp.ValidationIssue{
					Field:   "workflowTemplatesJson",
					Code:    "duplicate_binding",
					Message: "模板 " + tpl.ID + " 包含重复参数绑定：" + b.Name,
				})
				continue
			}
			seenBindings[low] = struct{}{}

			targetNode, exists := tpl.Graph[b.NodeID]
			if !exists {
				issues = append(issues, wp.ValidationIssue{
					Field:   "workflowTemplatesJson",
					Code:    "binding_node_not_found",
					Message: "模板 " + tpl.ID + " 参数 " + b.Name + " 指向不存在的节点 " + sanitizeLine(b.NodeID, nil, 64) + "。",
				})
				continue
			}
			if strings.TrimSpace(b.InputKey) == "" || len(b.InputKey) > 128 {
				issues = append(issues, wp.ValidationIssue{
					Field:   "workflowTemplatesJson",
					Code:    "invalid_binding_input_key",
					Message: "模板 " + tpl.ID + " 参数 " + b.Name + " 缺少有效 inputKey。",
				})
				continue
			}
			if existingVal, ok := targetNode.Inputs[b.InputKey]; ok {
				if _, isLink := isNodeLinkValue(existingVal); isLink {
					issues = append(issues, wp.ValidationIssue{
						Field:   "workflowTemplatesJson",
						Code:    "binding_targets_link",
						Message: "模板 " + tpl.ID + " 参数 " + b.Name + " 不能覆盖节点间的连线输入。",
					})
				}
			}
			switch strings.ToLower(strings.TrimSpace(b.Type)) {
			case "", "string", "integer", "number", "boolean", "enum":
			default:
				issues = append(issues, wp.ValidationIssue{
					Field:   "workflowTemplatesJson",
					Code:    "invalid_binding_type",
					Message: "模板 " + tpl.ID + " 参数 " + b.Name + " 类型不受支持。",
				})
			}
			if b.Widget != "" && !wp.UIWidget(b.Widget).Valid() {
				issues = append(issues, wp.ValidationIssue{
					Field:   "workflowTemplatesJson",
					Code:    "invalid_binding_widget",
					Message: "模板 " + tpl.ID + " 参数 " + b.Name + " 控件类型不受支持。",
				})
			}
			if b.Minimum != nil && b.Maximum != nil && *b.Minimum > *b.Maximum {
				issues = append(issues, wp.ValidationIssue{
					Field:   "workflowTemplatesJson",
					Code:    "invalid_bounds",
					Message: "模板 " + tpl.ID + " 参数 " + b.Name + " 最小值大于最大值。",
				})
			}
		}
	}

	if len(issues) > wp.MaxValidationIssues {
		issues = issues[:wp.MaxValidationIssues]
	}
	return templates, issues
}

func parseAndValidateComfyConfig(raw json.RawMessage) (parsedComfyConfig, []wp.ValidationIssue) {
	var cfg comfyConfig
	if err := wp.DecodeStrictWithLimit(raw, &cfg, wp.MaxConfigBytes); err != nil {
		return parsedComfyConfig{}, []wp.ValidationIssue{{
			Field:   "config",
			Code:    "invalid_config",
			Message: "ComfyUI 连接配置 JSON 无效或包含未声明字段。",
		}}
	}
	var issues []wp.ValidationIssue
	baseURL := ""
	if strings.TrimSpace(cfg.BaseURL) == "" {
		issues = append(issues, wp.ValidationIssue{
			Field:   "baseUrl",
			Code:    "required",
			Message: "必须填写 ComfyUI 服务地址（baseUrl）。",
		})
	} else {
		u, _, err := egress.ParseEndpointURL(strings.TrimSpace(cfg.BaseURL), cfg.AllowLoopbackHTTP)
		if err != nil {
			code := "invalid_url"
			msg := "服务地址必须为合法 HTTPS 地址（本地 ComfyUI 需显式启用回环 HTTP）。"
			if errors.Is(err, egress.ErrSSRFBlocked) {
				code = "ssrf_blocked"
				msg = "目标地址被安全策略拦截，禁止访问内网或未授权回环地址。"
			}
			issues = append(issues, wp.ValidationIssue{
				Field:   "baseUrl",
				Code:    code,
				Message: msg,
			})
		} else {
			baseURL = u.String()
		}
	}

	templates, tplIssues := parseWorkflowTemplates(cfg.WorkflowTemplatesJSON)
	issues = append(issues, tplIssues...)
	if len(issues) > wp.MaxValidationIssues {
		issues = issues[:wp.MaxValidationIssues]
	}
	return parsedComfyConfig{
		raw:       cfg,
		baseURL:   baseURL,
		templates: templates,
	}, issues
}

func (p *comfyProvider) ValidateConnection(_ context.Context, req wp.ValidateConnectionRequest) (wp.ValidateConnectionResult, error) {
	_, issues := parseAndValidateComfyConfig(req.Config)
	if rawTok, ok := req.Secrets["authToken"]; ok && rawTok != "" {
		if len(rawTok) > 4096 || strings.IndexFunc(rawTok, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		}) >= 0 {
			issues = append(issues, wp.ValidationIssue{
				Field:   "authToken",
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
	return wp.ValidateConnectionResult{Valid: true}, nil
}

func (p *comfyProvider) newClient(rawCfg json.RawMessage, secrets map[string]string, proxyURL string) (*egress.Client, parsedComfyConfig, string, error) {
	parsed, issues := parseAndValidateComfyConfig(rawCfg)
	if len(issues) > 0 {
		code := wp.CodeInvalidInput
		if issues[0].Code == "ssrf_blocked" {
			code = wp.CodeSSRFBlocked
		}
		return nil, parsedComfyConfig{}, "", wp.NewProviderError(code, issues[0].Message)
	}
	token := strings.TrimSpace(secrets["authToken"])
	if token != "" && strings.IndexFunc(token, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return nil, parsedComfyConfig{}, "", wp.NewProviderError(wp.CodeInvalidInput, "反代访问令牌包含非法字符。")
	}
	timeout := p.timeout
	if timeout <= 0 {
		timeout = defaultComfyTimeout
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
			return nil, parsedComfyConfig{}, "", wp.NewProviderError(wp.CodeSSRFBlocked, "目标地址被安全策略拦截。")
		}
		return nil, parsedComfyConfig{}, "", wp.NewProviderError(wp.CodeInvalidInput, "无法初始化 ComfyUI 出站连接。")
	}
	return client, parsed, token, nil
}

func findTemplate(templates []workflowTemplate, ref string) (workflowTemplate, bool) {
	for _, tpl := range templates {
		if tpl.ID == ref {
			return tpl, true
		}
	}
	return workflowTemplate{}, false
}

func redactHostPaths(s string) string {
	s = winAbsPathRe.ReplaceAllString(s, "[PATH]")
	s = unixAbsPathRe.ReplaceAllString(s, "[PATH]")
	return s
}

func sanitizeLine(s string, secrets map[string]string, maxBytes int) string {
	return wp.SanitizeMessageWithLimit(redactHostPaths(s), secrets, maxBytes)
}
