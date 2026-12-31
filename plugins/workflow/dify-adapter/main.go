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
	maxFrameBytes     = 4 << 20
	maxBodyBytes      = 2 << 20
	maxStreamBytes    = 4 << 20
	maxStepEventsCap  = 128
	maxProgressEmits  = 200
	defaultPageLimit  = 20
	maxPageLimit      = 100
)

type object = map[string]any

type difyConfig struct {
	BaseURL           string `json:"baseUrl"`
	AllowLoopbackHTTP bool   `json:"allowLoopbackHttp,omitempty"`
}

type difyProvider struct {
	lookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	dialRaw     func(ctx context.Context, network, pinnedAddress string) (net.Conn, error)
	now         func() time.Time
}

var (
	_ wp.Provider          = (*difyProvider)(nil)
	_ wp.WorkflowGetter    = (*difyProvider)(nil)
	_ wp.InputSchemaGetter = (*difyProvider)(nil)
	_ wp.RunGetter         = (*difyProvider)(nil)
	_ wp.RunLister         = (*difyProvider)(nil)
	_ wp.RunCanceler       = (*difyProvider)(nil)
)

func newDifyProvider() *difyProvider {
	return &difyProvider{now: time.Now}
}

func (p *difyProvider) nowUTC() time.Time {
	if p != nil && p.now != nil {
		return p.now().UTC()
	}
	return time.Now().UTC()
}

func (p *difyProvider) Describe() wp.ProviderDescriptor {
	return wp.ProviderDescriptor{
		Contract:     wp.Contract,
		ProviderType: "dify",
		DisplayName:  "Dify 工作流",
		Description:  "连接已发布的 Dify 工作流应用，自动转换输入表单，支持同步与流式进度执行、运行查询与任务停止。",
		TopologyMode: wp.TopologySingleApp,
		Capabilities: []wp.Capability{
			wp.CapabilityGetWorkflow,
			wp.CapabilityInputSchema,
			wp.CapabilityGetRun,
			wp.CapabilityListRuns,
			wp.CapabilityCancelRun,
			wp.CapabilityStreamingEvents,
			wp.CapabilityVersionPin,
		},
		DispatchModes: []wp.DispatchMode{
			wp.DispatchSync,
			wp.DispatchStream,
		},
		ConnectionConfigSchema: wp.OptionsSchema{
			Type: "object",
			Properties: map[string]wp.OptionProperty{
				"baseUrl": {
					Type:        "string",
					Title:       "Dify 接口地址",
					Description: "以 /v1 结尾的 Dify 应用接口地址（云端默认为 https://api.dify.ai/v1）。",
					Placeholder: "https://api.dify.ai/v1",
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
				Label:       "应用 API Key",
				Type:        "secret",
				Required:    true,
				UIWidget:    wp.WidgetPassword,
				Placeholder: "请输入 Dify 工作流应用密钥",
				Description: "Dify 应用专属密钥，由空间凭据保险箱保管，仅通过鉴权请求头发送。",
			},
		},
		ListRunFilters: []wp.FilterSpec{
			{
				Key:         "keyword",
				Label:       "关键词",
				Type:        "string",
				UIWidget:    wp.WidgetInput,
				Placeholder: "按运行内容筛选",
			},
			{
				Key:         "user",
				Label:       "执行用户标识",
				Type:        "string",
				UIWidget:    wp.WidgetInput,
				Placeholder: "按调用方标识筛选",
			},
		},
	}
}

func (p *difyProvider) ValidateConnection(_ context.Context, req wp.ValidateConnectionRequest) (wp.ValidateConnectionResult, error) {
	var cfg difyConfig
	if err := wp.DecodeStrictWithLimit(req.Config, &cfg, maxFrameBytes); err != nil {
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
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		issues = append(issues, wp.ValidationIssue{
			Field:   "baseUrl",
			Code:    "required",
			Message: "必须填写 Dify 接口地址。",
		})
	} else {
		u, _, err := egress.ParseEndpointURL(baseURL, cfg.AllowLoopbackHTTP)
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
				Message: "Dify 接口地址格式无效，须使用以 /v1 结尾的 HTTPS 地址。",
			})
		case !strings.HasSuffix(u.Path, "/v1"):
			issues = append(issues, wp.ValidationIssue{
				Field:   "baseUrl",
				Code:    "missing_v1_suffix",
				Message: "Dify 接口地址路径必须以 /v1 结尾。",
			})
		}
	}

	if !req.HasSecret("apiKey") {
		issues = append(issues, wp.ValidationIssue{
			Field:   "apiKey",
			Code:    "required",
			Message: "必须配置 Dify 应用 API Key。",
		})
	} else if rawKey, ok := req.Secrets["apiKey"]; ok && !validAPIKey(rawKey) {
		issues = append(issues, wp.ValidationIssue{
			Field:   "apiKey",
			Code:    "invalid_secret",
			Message: "Dify 应用 API Key 不能包含空白或控制字符，且长度不得超过 4096 字节。",
		})
	}

	if len(issues) > 0 {
		return wp.ValidateConnectionResult{Valid: false, Issues: issues}, nil
	}
	return wp.ValidateConnectionResult{Valid: true}, nil
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	if err := wp.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, newDifyProvider(), wp.ServeOptions{
		MaxFrameBytes: maxFrameBytes,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "Dify workflow provider worker failed")
		os.Exit(1)
	}
}

func validAPIKey(key string) bool {
	return key != "" && len(key) <= 4096 && utf8.ValidString(key) &&
		strings.TrimSpace(key) == key && !strings.ContainsAny(key, " \t\r\n") &&
		strings.IndexFunc(key, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
		}) < 0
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

func str(v any) string { s, _ := v.(string); return s }
func obj(v any) object { m, _ := v.(object); return m }

func nonNegInt64(v any) int64 {
	switch x := v.(type) {
	case jsonNumber:
		i, err := x.Int64()
		if err != nil || i < 0 || i > 1<<53-1 {
			return 0
		}
		return i
	case int64:
		if x < 0 {
			return 0
		}
		return x
	case int:
		if x < 0 {
			return 0
		}
		return int64(x)
	default:
		return 0
	}
}

func unixSecondsToRFC3339(ts int64) string {
	if ts <= 0 {
		return ""
	}
	return time.Unix(ts, 0).UTC().Format(time.RFC3339)
}
