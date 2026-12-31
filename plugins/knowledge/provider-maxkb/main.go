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

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider/egress"
)

const (
	maxFrameBytes    = 4 << 20
	maxBodyBytes     = 2 << 20
	defaultPageLimit = 20
	maxPageLimit     = 100
)

type object = map[string]any

type maxkbConfig struct {
	BaseURL           string `json:"baseUrl"`
	AllowLoopbackHTTP bool   `json:"allowLoopbackHttp,omitempty"`
	DefaultDatasetID  string `json:"defaultDatasetId,omitempty"`
	AuthScheme        string `json:"authScheme,omitempty"`
}

type maxkbProvider struct {
	lookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	dialRaw     func(ctx context.Context, network, pinnedAddress string) (net.Conn, error)
	now         func() time.Time
}

var (
	_ kp.Provider       = (*maxkbProvider)(nil)
	_ kp.DatasetLister  = (*maxkbProvider)(nil)
	_ kp.DatasetGetter  = (*maxkbProvider)(nil)
	_ kp.DocumentLister = (*maxkbProvider)(nil)
	_ kp.DocumentGetter = (*maxkbProvider)(nil)
	_ kp.ChunkLister    = (*maxkbProvider)(nil)
)

func newMaxKBProvider() *maxkbProvider {
	return &maxkbProvider{now: time.Now}
}

func (p *maxkbProvider) nowUTC() time.Time {
	if p != nil && p.now != nil {
		return p.now().UTC()
	}
	return time.Now().UTC()
}

func (p *maxkbProvider) Describe() kp.ProviderDescriptor {
	zero, one := 0.0, 1.0
	return kp.ProviderDescriptor{
		Contract:          kp.Contract,
		ProviderType:      "maxkb",
		DisplayName:       "MaxKB 知识库引擎",
		Description:       "通过 MaxKB 公开 HTTP REST API 以 Clean-Room 方式连接外部 MaxKB 服务，支持数据集与文档目录浏览、段落查看与混合命中检索。",
		TopologyMode:      kp.TopologyMultiDataset,
		CitationGuarantee: kp.CitationGuaranteeExternalClue,
		Capabilities: []kp.Capability{
			kp.CapabilityListDatasets,
			kp.CapabilityGetDataset,
			kp.CapabilityListDocuments,
			kp.CapabilityGetDocument,
			kp.CapabilityListChunks,
			kp.CapabilityHybridSearch,
			kp.CapabilityUIApp,
		},
		ConnectionConfigSchema: kp.OptionsSchema{
			Type: "object",
			Properties: map[string]kp.OptionProperty{
				"baseUrl": {
					Type:        "string",
					Title:       "MaxKB 服务地址",
					Description: "MaxKB 服务根地址或 /api 接口前缀（例如 https://maxkb.example.com）。",
					Placeholder: "https://maxkb.example.com",
					MaxLength:   2048,
					UIWidget:    kp.WidgetURL,
					Order:       1,
				},
				"allowLoopbackHttp": {
					Type:        "boolean",
					Title:       "允许本机回环 HTTP",
					Description: "仅用于本机自托管部署或本地联调，开启后允许访问 127.0.0.1 或 ::1。",
					Default:     false,
					UIWidget:    kp.WidgetSwitch,
					Order:       2,
				},
				"defaultDatasetId": {
					Type:        "string",
					Title:       "默认知识库 ID",
					Description: "可选。检索未显式传入 datasetRef 时回退到此知识库。",
					Placeholder: "dataset-uuid",
					MaxLength:   128,
					UIWidget:    kp.WidgetInput,
					Order:       3,
				},
				"authScheme": {
					Type:        "enum",
					Title:       "鉴权头格式",
					Description: "原生 MaxKB API Key 使用 raw（Authorization: <key>）；如经反代网关改写可选 bearer。",
					Enum:        []string{"raw", "bearer"},
					Default:     "raw",
					UIWidget:    kp.WidgetSelect,
					Order:       4,
				},
			},
			Required:             []string{"baseUrl"},
			AdditionalProperties: false,
		},
		SecretFields: []kp.FieldSpec{
			{
				Key:         "apiKey",
				Label:       "MaxKB API Key",
				Type:        "secret",
				Required:    true,
				UIWidget:    kp.WidgetPassword,
				Placeholder: "请输入 MaxKB API Key",
				Description: "由空间凭据保险箱加密保管，仅在运行期通过 Authorization 请求头发送到目标 MaxKB 服务。",
			},
		},
		RetrievalConfigSchema: &kp.OptionsSchema{
			Type: "object",
			Properties: map[string]kp.OptionProperty{
				"searchMode": {
					Type:        "enum",
					Title:       "检索模式",
					Description: "对应 MaxKB hit_test 的 search_mode（embedding / keywords / blend）。",
					Enum:        []string{"embedding", "keywords", "blend"},
					Default:     "blend",
					UIWidget:    kp.WidgetSelect,
					Order:       1,
				},
				"similarity": {
					Type:        "number",
					Title:       "最低相似度阈值",
					Description: "过滤低于该相似度的候选段落（0.0 - 1.0）。",
					Minimum:     &zero,
					Maximum:     &one,
					Default:     0.2,
					UIWidget:    kp.WidgetNumber,
					Order:       2,
				},
			},
			Required:             []string{},
			AdditionalProperties: false,
		},
		ListDatasetFilters: []kp.FilterSpec{
			{
				Key:         "query",
				Label:       "知识库名称",
				Type:        "string",
				UIWidget:    kp.WidgetInput,
				Placeholder: "按名称关键词筛选",
			},
		},
		ListDocumentFilters: []kp.FilterSpec{
			{
				Key:         "query",
				Label:       "文档名称",
				Type:        "string",
				UIWidget:    kp.WidgetInput,
				Placeholder: "按文档标题筛选",
			},
			{
				Key:      "parseStatus",
				Label:    "向量化状态",
				Type:     "enum",
				UIWidget: kp.WidgetSelect,
				Options:  []string{"pending", "parsing", "ready", "failed", "unsupported"},
			},
		},
	}
}

func (p *maxkbProvider) ValidateConnection(_ context.Context, req kp.ValidateConnectionRequest) (kp.ValidateConnectionResult, error) {
	var cfg maxkbConfig
	if err := kp.DecodeStrictWithLimit(req.Config, &cfg, maxFrameBytes); err != nil {
		return kp.ValidateConnectionResult{
			Valid: false,
			Issues: []kp.ValidationIssue{
				{
					Field:   "config",
					Code:    "invalid_format",
					Message: "连接配置格式无效，请检查字段类型与必填项。",
				},
			},
		}, nil
	}

	var issues []kp.ValidationIssue
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		issues = append(issues, kp.ValidationIssue{
			Field:   "baseUrl",
			Code:    "required",
			Message: "必须填写 MaxKB 服务地址。",
		})
	} else {
		_, _, err := egress.ParseEndpointURL(baseURL, cfg.AllowLoopbackHTTP)
		switch {
		case errors.Is(err, egress.ErrSSRFBlocked):
			issues = append(issues, kp.ValidationIssue{
				Field:   "baseUrl",
				Code:    "blocked_endpoint",
				Message: "目标地址受出网安全策略拦截，请使用公网 HTTPS 地址或显式开启本机回环选项。",
			})
		case err != nil:
			issues = append(issues, kp.ValidationIssue{
				Field:   "baseUrl",
				Code:    "invalid_url",
				Message: "MaxKB 服务地址无效，须为规范 HTTPS 地址或已开启回环的本机地址。",
			})
		}
	}

	if ds := strings.TrimSpace(cfg.DefaultDatasetID); ds != "" && !safeIDRe.MatchString(ds) {
		issues = append(issues, kp.ValidationIssue{
			Field:   "defaultDatasetId",
			Code:    "invalid_id",
			Message: "默认知识库 ID 仅允许字母、数字、点、下划线、冒号与连字符。",
		})
	}

	scheme := strings.ToLower(strings.TrimSpace(cfg.AuthScheme))
	if scheme != "" && scheme != "raw" && scheme != "bearer" {
		issues = append(issues, kp.ValidationIssue{
			Field:   "authScheme",
			Code:    "invalid_enum",
			Message: "authScheme 仅支持 raw 或 bearer。",
		})
	}

	if !req.HasSecret("apiKey") {
		issues = append(issues, kp.ValidationIssue{
			Field:   "apiKey",
			Code:    "required",
			Message: "必须配置 MaxKB API Key。",
		})
	} else if rawKey, ok := req.Secrets["apiKey"]; ok && !validAPIKey(rawKey) {
		issues = append(issues, kp.ValidationIssue{
			Field:   "apiKey",
			Code:    "invalid_secret",
			Message: "MaxKB API Key 不能包含空白或控制字符，且长度不得超过 4096 字节。",
		})
	}

	if len(issues) > 0 {
		return kp.ValidateConnectionResult{Valid: false, Issues: issues}, nil
	}
	return kp.ValidateConnectionResult{Valid: true}, nil
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	if err := kp.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, newMaxKBProvider(), kp.ServeOptions{
		MaxFrameBytes: maxFrameBytes,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "MaxKB knowledge provider worker failed")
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
