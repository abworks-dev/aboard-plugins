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

type ragflowConfig struct {
	BaseURL           string `json:"baseUrl"`
	AllowLoopbackHTTP bool   `json:"allowLoopbackHttp,omitempty"`
	DefaultDatasetID  string `json:"defaultDatasetId,omitempty"`
}

type ragflowProvider struct {
	lookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	dialRaw     func(ctx context.Context, network, pinnedAddress string) (net.Conn, error)
	now         func() time.Time
}

var (
	_ kp.Provider            = (*ragflowProvider)(nil)
	_ kp.DatasetLister       = (*ragflowProvider)(nil)
	_ kp.DatasetGetter       = (*ragflowProvider)(nil)
	_ kp.DatasetCreator      = (*ragflowProvider)(nil)
	_ kp.DocumentLister      = (*ragflowProvider)(nil)
	_ kp.DocumentGetter      = (*ragflowProvider)(nil)
	_ kp.DocumentIngester    = (*ragflowProvider)(nil)
	_ kp.ParseTrigger        = (*ragflowProvider)(nil)
	_ kp.DocumentDeleter     = (*ragflowProvider)(nil)
	_ kp.ChunkLister         = (*ragflowProvider)(nil)
	_ kp.ChunkUpdater        = (*ragflowProvider)(nil)
	_ kp.IngestJobGetter     = (*ragflowProvider)(nil)
	_ kp.PipelineDSLExporter = (*ragflowProvider)(nil)
)

func newRAGFlowProvider() *ragflowProvider {
	return &ragflowProvider{now: time.Now}
}

func (p *ragflowProvider) nowUTC() time.Time {
	if p != nil && p.now != nil {
		return p.now().UTC()
	}
	return time.Now().UTC()
}

func (p *ragflowProvider) Describe() kp.ProviderDescriptor {
	zero, one := 0.0, 1.0
	minTokens, maxTokens := 64.0, 2048.0
	return kp.ProviderDescriptor{
		Contract:          kp.Contract,
		ProviderType:      "ragflow",
		DisplayName:       "RAGFlow 知识库引擎",
		Description:       "连接官方或自托管 RAGFlow 知识库服务，提供数据集与文档管理、切片编辑、混合检索、PDF 视觉坐标溯源及管道 DSL 脱敏导出。",
		TopologyMode:      kp.TopologyMultiDataset,
		CitationGuarantee: kp.CitationGuaranteeSnapshotVerifiable,
		Capabilities: []kp.Capability{
			kp.CapabilityListDatasets,
			kp.CapabilityGetDataset,
			kp.CapabilityCreateDataset,
			kp.CapabilityListDocuments,
			kp.CapabilityGetDocument,
			kp.CapabilityIngestDocument,
			kp.CapabilityTriggerParse,
			kp.CapabilityDeleteDocument,
			kp.CapabilityListChunks,
			kp.CapabilityEditChunk,
			kp.CapabilityMetadataFilter,
			kp.CapabilityHybridSearch,
			kp.CapabilityRerank,
			kp.CapabilityListQuestions,
			kp.CapabilityDSLExport,
			kp.CapabilityStreamingEvents,
			kp.CapabilityIdempotencyKey,
			kp.CapabilityUIApp,
		},
		ConnectionConfigSchema: kp.OptionsSchema{
			Type: "object",
			Properties: map[string]kp.OptionProperty{
				"baseUrl": {
					Type:        "string",
					Title:       "RAGFlow 服务地址",
					Description: "RAGFlow 服务根地址或 /api/v1 接口前缀（如 https://ragflow.example.com）。",
					Placeholder: "https://ragflow.example.com",
					MaxLength:   2048,
					UIWidget:    kp.WidgetURL,
					Order:       1,
				},
				"allowLoopbackHttp": {
					Type:        "boolean",
					Title:       "允许本机回环 HTTP",
					Description: "仅用于本机自托管部署或本地测试，开启后允许访问 127.0.0.1 或 ::1。",
					Default:     false,
					UIWidget:    kp.WidgetSwitch,
					Order:       2,
				},
				"defaultDatasetId": {
					Type:        "string",
					Title:       "默认数据集 ID",
					Description: "可选。检索未指定 datasetRef 时回退到此数据集。",
					Placeholder: "ds-default",
					MaxLength:   128,
					UIWidget:    kp.WidgetInput,
					Order:       3,
				},
			},
			Required:             []string{"baseUrl"},
			AdditionalProperties: false,
		},
		SecretFields: []kp.FieldSpec{
			{
				Key:         "apiKey",
				Label:       "RAGFlow API Key",
				Type:        "secret",
				Required:    true,
				UIWidget:    kp.WidgetPassword,
				Placeholder: "请输入 RAGFlow API Key",
				Description: "由空间凭据保险箱保管，仅通过 Authorization 请求头发送到目标 RAGFlow 服务。",
			},
		},
		RetrievalConfigSchema: &kp.OptionsSchema{
			Type: "object",
			Properties: map[string]kp.OptionProperty{
				"similarityThreshold": {
					Type:        "number",
					Title:       "最低相似度阈值",
					Description: "过滤低于该综合相似度的候选片段。",
					Minimum:     &zero,
					Maximum:     &one,
					Default:     0.2,
					UIWidget:    kp.WidgetNumber,
					Order:       1,
				},
				"vectorSimilarityWeight": {
					Type:        "number",
					Title:       "向量相似度权重",
					Description: "混合检索中向量得分与词项得分的加权比例。",
					Minimum:     &zero,
					Maximum:     &one,
					Default:     0.3,
					UIWidget:    kp.WidgetNumber,
					Order:       2,
				},
				"keyword": {
					Type:     "boolean",
					Title:    "启用关键词匹配",
					Default:  false,
					UIWidget: kp.WidgetSwitch,
					Order:    3,
				},
				"highlight": {
					Type:     "boolean",
					Title:    "返回命中高亮标记",
					Default:  false,
					UIWidget: kp.WidgetSwitch,
					Order:    4,
				},
				"rerankId": {
					Type:        "string",
					Title:       "重排模型标识",
					Placeholder: "可选重排模型 ID",
					MaxLength:   128,
					UIWidget:    kp.WidgetInput,
					Order:       5,
				},
			},
			Required:             []string{},
			AdditionalProperties: false,
		},
		IngestConfigSchema: &kp.OptionsSchema{
			Type: "object",
			Properties: map[string]kp.OptionProperty{
				"chunkMethod": {
					Type:  "enum",
					Title: "解析分块模板",
					Enum: []string{
						"naive", "manual", "qa", "table", "paper",
						"book", "laws", "presentation", "picture", "one", "knowledge_graph",
					},
					Default:  "naive",
					UIWidget: kp.WidgetSelect,
					Order:    1,
				},
				"chunkTokenNum": {
					Type:     "integer",
					Title:    "切片 Token 上限",
					Minimum:  &minTokens,
					Maximum:  &maxTokens,
					Default:  512,
					UIWidget: kp.WidgetNumber,
					Order:    2,
				},
				"autoParse": {
					Type:     "boolean",
					Title:    "上传后自动建议解析",
					Default:  true,
					UIWidget: kp.WidgetSwitch,
					Order:    3,
				},
			},
			Required:             []string{},
			AdditionalProperties: false,
		},
		ListDatasetFilters: []kp.FilterSpec{
			{
				Key:         "query",
				Label:       "名称检索",
				Type:        "string",
				UIWidget:    kp.WidgetInput,
				Placeholder: "按数据集名称筛选",
			},
			{
				Key:      "chunkMethod",
				Label:    "解析模板",
				Type:     "enum",
				UIWidget: kp.WidgetSelect,
				Options:  []string{"naive", "manual", "qa", "table", "paper", "book", "laws", "presentation", "one"},
			},
		},
		ListDocumentFilters: []kp.FilterSpec{
			{
				Key:         "query",
				Label:       "文档关键词",
				Type:        "string",
				UIWidget:    kp.WidgetInput,
				Placeholder: "按文档名称筛选",
			},
			{
				Key:      "parseStatus",
				Label:    "解析状态",
				Type:     "enum",
				UIWidget: kp.WidgetSelect,
				Options:  []string{"pending", "parsing", "ready", "failed", "stale", "unsupported"},
			},
		},
		WorkflowHooks: ragflowWorkflowHooks(),
	}
}

func ragflowWorkflowHooks() []kp.WorkflowHookSpec {
	preIn := kp.OptionsSchema{
		Type: "object",
		Properties: map[string]kp.OptionProperty{
			"datasetRef": {Type: "string", Title: "数据集 ID", MaxLength: 128, UIWidget: kp.WidgetInput, Order: 1},
			"title":      {Type: "string", Title: "文档标题", MaxLength: 256, UIWidget: kp.WidgetInput, Order: 2},
			"mimeType":   {Type: "string", Title: "媒体类型", MaxLength: 128, UIWidget: kp.WidgetInput, Order: 3},
		},
		Required:             []string{"datasetRef", "title"},
		AdditionalProperties: false,
	}
	preOut := kp.OptionsSchema{
		Type: "object",
		Properties: map[string]kp.OptionProperty{
			"approved": {Type: "boolean", Title: "允许入库", UIWidget: kp.WidgetSwitch, Order: 1},
			"summary":  {Type: "string", Title: "预处理摘要", MaxLength: 1024, UIWidget: kp.WidgetTextarea, Order: 2},
		},
		Required:             []string{"approved"},
		AdditionalProperties: false,
	}
	postIn := kp.OptionsSchema{
		Type: "object",
		Properties: map[string]kp.OptionProperty{
			"datasetRef": {Type: "string", Title: "数据集 ID", MaxLength: 128, UIWidget: kp.WidgetInput, Order: 1},
			"documentId": {Type: "string", Title: "文档 ID", MaxLength: 128, UIWidget: kp.WidgetInput, Order: 2},
			"chunkCount": {Type: "integer", Title: "切片数量", UIWidget: kp.WidgetNumber, Order: 3},
		},
		Required:             []string{"datasetRef", "documentId"},
		AdditionalProperties: false,
	}
	postOut := kp.OptionsSchema{
		Type: "object",
		Properties: map[string]kp.OptionProperty{
			"passed":  {Type: "boolean", Title: "质检通过", UIWidget: kp.WidgetSwitch, Order: 1},
			"summary": {Type: "string", Title: "质检说明", MaxLength: 1024, UIWidget: kp.WidgetTextarea, Order: 2},
		},
		Required:             []string{"passed"},
		AdditionalProperties: false,
	}
	deepIn := kp.OptionsSchema{
		Type: "object",
		Properties: map[string]kp.OptionProperty{
			"datasetRef": {Type: "string", Title: "数据集 ID", MaxLength: 128, UIWidget: kp.WidgetInput, Order: 1},
			"query":      {Type: "string", Title: "深度问答问题", MaxLength: 2048, UIWidget: kp.WidgetTextarea, Order: 2},
		},
		Required:             []string{"query"},
		AdditionalProperties: false,
	}
	deepOut := kp.OptionsSchema{
		Type: "object",
		Properties: map[string]kp.OptionProperty{
			"answer": {Type: "string", Title: "综合作答", MaxLength: 8192, UIWidget: kp.WidgetTextarea, Order: 1},
		},
		Required:             []string{"answer"},
		AdditionalProperties: false,
	}
	return []kp.WorkflowHookSpec{
		{
			HookID:       kp.HookPreIngest,
			Label:        "入库前脱敏与分类审批",
			Description:  "由 Host 在文档上传至 RAGFlow 前异步触发已发布工作流完成合规审查与预处理。",
			InputSchema:  preIn,
			OutputSchema: preOut,
		},
		{
			HookID:       kp.HookPostParse,
			Label:        "解析后切片质检与发布审批",
			Description:  "由 Host 在 RAGFlow 文档解析完成后异步触发工作流抽检切片质量并人工确认。",
			InputSchema:  postIn,
			OutputSchema: postOut,
		},
		{
			HookID:       kp.HookDeepQA,
			Label:        "多跳深度检索问答编排",
			Description:  "由 Host 编排多数据集检索、证据综合与人工复核的深度问答流程。",
			InputSchema:  deepIn,
			OutputSchema: deepOut,
		},
	}
}

func (p *ragflowProvider) ValidateConnection(_ context.Context, req kp.ValidateConnectionRequest) (kp.ValidateConnectionResult, error) {
	var cfg ragflowConfig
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
			Message: "必须填写 RAGFlow 服务地址。",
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
				Message: "RAGFlow 服务地址无效，须为规范 HTTPS 地址或已开启回环的本机地址。",
			})
		}
	}

	if ds := strings.TrimSpace(cfg.DefaultDatasetID); ds != "" && !safeIDRe.MatchString(ds) {
		issues = append(issues, kp.ValidationIssue{
			Field:   "defaultDatasetId",
			Code:    "invalid_id",
			Message: "默认数据集 ID 仅允许字母、数字、点、下划线、冒号与连字符。",
		})
	}

	if !req.HasSecret("apiKey") {
		issues = append(issues, kp.ValidationIssue{
			Field:   "apiKey",
			Code:    "required",
			Message: "必须配置 RAGFlow API Key。",
		})
	} else if rawKey, ok := req.Secrets["apiKey"]; ok && !validAPIKey(rawKey) {
		issues = append(issues, kp.ValidationIssue{
			Field:   "apiKey",
			Code:    "invalid_secret",
			Message: "RAGFlow API Key 不能包含空白或控制字符，且长度不得超过 4096 字节。",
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
	if err := kp.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, newRAGFlowProvider(), kp.ServeOptions{
		MaxFrameBytes: maxFrameBytes,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "RAGFlow knowledge provider worker failed")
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
