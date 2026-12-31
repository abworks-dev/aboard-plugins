package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
	kpegress "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider/egress"
)

type difyKnowledgeConfig struct {
	BaseURL           string `json:"baseUrl"`
	AllowLoopbackHTTP bool   `json:"allowLoopbackHttp,omitempty"`
	DefaultDatasetID  string `json:"defaultDatasetId,omitempty"`
}

type difyKnowledgeProvider struct {
	lookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	dialRaw     func(ctx context.Context, network, pinnedAddress string) (net.Conn, error)
	now         func() time.Time
}

var (
	_ kp.Provider            = (*difyKnowledgeProvider)(nil)
	_ kp.DatasetLister       = (*difyKnowledgeProvider)(nil)
	_ kp.DatasetGetter       = (*difyKnowledgeProvider)(nil)
	_ kp.DatasetCreator      = (*difyKnowledgeProvider)(nil)
	_ kp.DocumentLister      = (*difyKnowledgeProvider)(nil)
	_ kp.DocumentGetter      = (*difyKnowledgeProvider)(nil)
	_ kp.DocumentIngester    = (*difyKnowledgeProvider)(nil)
	_ kp.ParseTrigger        = (*difyKnowledgeProvider)(nil)
	_ kp.DocumentDeleter     = (*difyKnowledgeProvider)(nil)
	_ kp.ChunkLister         = (*difyKnowledgeProvider)(nil)
	_ kp.ChunkUpdater        = (*difyKnowledgeProvider)(nil)
	_ kp.IngestJobGetter     = (*difyKnowledgeProvider)(nil)
	_ kp.PipelineDSLExporter = (*difyKnowledgeProvider)(nil)
)

func newDifyKnowledgeProvider() *difyKnowledgeProvider {
	return &difyKnowledgeProvider{now: time.Now}
}

func (p *difyKnowledgeProvider) nowUTC() time.Time {
	if p != nil && p.now != nil {
		return p.now().UTC()
	}
	return time.Now().UTC()
}

func (p *difyKnowledgeProvider) Describe() kp.ProviderDescriptor {
	zero, one := 0.0, 1.0
	return kp.ProviderDescriptor{
		Contract:          kp.Contract,
		ProviderType:      "dify",
		DisplayName:       "Dify 知识库引擎",
		Description:       "通过独立知识库密钥槽位连接 Dify Knowledge API，支持数据集浏览、文档入库、分段维护、混合检索与管道 DSL 脱敏导出。",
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
			kp.CapabilityHybridSearch,
			kp.CapabilityRerank,
			kp.CapabilityDSLExport,
			kp.CapabilityStreamingEvents,
			kp.CapabilityIdempotencyKey,
		},
		ConnectionConfigSchema: kp.OptionsSchema{
			Type: "object",
			Properties: map[string]kp.OptionProperty{
				"baseUrl": {
					Type:        "string",
					Title:       "Dify API 地址",
					Description: "以 /v1 结尾的 Dify 服务地址（云端为 https://api.dify.ai/v1）。",
					Placeholder: "https://api.dify.ai/v1",
					MaxLength:   2048,
					UIWidget:    kp.WidgetURL,
					Order:       1,
				},
				"allowLoopbackHttp": {
					Type:        "boolean",
					Title:       "允许本机回环 HTTP",
					Description: "仅用于本机自托管 Dify 或离线验证，开启后允许访问 127.0.0.1 / ::1。",
					Default:     false,
					UIWidget:    kp.WidgetSwitch,
					Order:       2,
				},
				"defaultDatasetId": {
					Type:        "string",
					Title:       "默认知识库 ID",
					Description: "可选。未指定 datasetRef 时回退到此 Dify 数据集。",
					MaxLength:   128,
					UIWidget:    kp.WidgetInput,
					Order:       3,
				},
			},
			Required:             []string{"baseUrl"},
			AdditionalProperties: false,
		},
		// D4: Strictly isolated knowledge domain secret slot (never reuses workflowApiKey!).
		SecretFields: []kp.FieldSpec{
			{
				Key:         "datasetApiKey",
				Label:       "Dify 知识库 Dataset API Key",
				Type:        "secret",
				Required:    true,
				UIWidget:    kp.WidgetPassword,
				Placeholder: "请输入 Dify 知识库专属 API Key",
				Description: "仅用于 knowledge.provider 能力域调用 Dify Knowledge API，与工作流密钥严格分槽隔离。",
			},
		},
		RetrievalConfigSchema: &kp.OptionsSchema{
			Type: "object",
			Properties: map[string]kp.OptionProperty{
				"searchMethod": {
					Type:     "enum",
					Title:    "检索模式",
					Enum:     []string{"hybrid_search", "semantic_search", "full_text_search", "keyword_search"},
					Default:  "hybrid_search",
					UIWidget: kp.WidgetSelect,
					Order:    1,
				},
				"rerankingEnable": {
					Type:     "boolean",
					Title:    "启用重排模型",
					Default:  false,
					UIWidget: kp.WidgetSwitch,
					Order:    2,
				},
				"scoreThreshold": {
					Type:     "number",
					Title:    "相似度阈值",
					Minimum:  &zero,
					Maximum:  &one,
					Default:  0.5,
					UIWidget: kp.WidgetNumber,
					Order:    3,
				},
			},
			Required:             []string{},
			AdditionalProperties: false,
		},
		IngestConfigSchema: &kp.OptionsSchema{
			Type: "object",
			Properties: map[string]kp.OptionProperty{
				"indexingTechnique": {
					Type:     "enum",
					Title:    "索引模式",
					Enum:     []string{"high_quality", "economy"},
					Default:  "high_quality",
					UIWidget: kp.WidgetSelect,
					Order:    1,
				},
				"docForm": {
					Type:     "enum",
					Title:    "文档组织形态",
					Enum:     []string{"text_model", "hierarchical_model", "qa_model"},
					Default:  "text_model",
					UIWidget: kp.WidgetSelect,
					Order:    2,
				},
			},
			Required:             []string{},
			AdditionalProperties: false,
		},
		ListDatasetFilters: []kp.FilterSpec{
			{Key: "query", Label: "关键词", Type: "string", UIWidget: kp.WidgetInput, Placeholder: "按知识库名称筛选"},
		},
		ListDocumentFilters: []kp.FilterSpec{
			{Key: "query", Label: "文档名", Type: "string", UIWidget: kp.WidgetInput, Placeholder: "按文档名筛选"},
		},
		WorkflowHooks: difyKnowledgeHooks(),
	}
}

func difyKnowledgeHooks() []kp.WorkflowHookSpec {
	empty := kp.EmptyOptionsSchema()
	return []kp.WorkflowHookSpec{
		{
			HookID:       kp.HookPreIngest,
			Label:        "Dify 入库前合规清洗",
			Description:  "在向 Dify 写入文档前由 Host 异步触发预处理工作流。",
			InputSchema:  empty,
			OutputSchema: empty,
		},
		{
			HookID:       kp.HookPostParse,
			Label:        "Dify 分段索引后质检审批",
			Description:  "在 Dify 完成文档分段与索引后由 Host 异步触发人工质检审批流。",
			InputSchema:  empty,
			OutputSchema: empty,
		},
		{
			HookID:       kp.HookDeepQA,
			Label:        "Dify 知识检索与工作流深度问答",
			Description:  "由 Host 串联知识库检索与工作流编排完成可溯源深度问答。",
			InputSchema:  empty,
			OutputSchema: empty,
		},
	}
}

func (p *difyKnowledgeProvider) ValidateConnection(_ context.Context, req kp.ValidateConnectionRequest) (kp.ValidateConnectionResult, error) {
	var cfg difyKnowledgeConfig
	if err := kp.DecodeStrictWithLimit(req.Config, &cfg, maxFrameBytes); err != nil {
		return kp.ValidateConnectionResult{
			Valid:  false,
			Issues: []kp.ValidationIssue{{Field: "config", Code: "invalid_format", Message: "Dify 知识库连接配置格式无效。"}},
		}, nil
	}
	var issues []kp.ValidationIssue
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		issues = append(issues, kp.ValidationIssue{Field: "baseUrl", Code: "required", Message: "必须填写以 /v1 结尾的 Dify API 地址。"})
	} else {
		u, _, err := kpegress.ParseEndpointURL(baseURL, cfg.AllowLoopbackHTTP)
		switch {
		case errors.Is(err, kpegress.ErrSSRFBlocked):
			issues = append(issues, kp.ValidationIssue{Field: "baseUrl", Code: "blocked_endpoint", Message: "目标地址受安全出网边界拦截。"})
		case err != nil:
			issues = append(issues, kp.ValidationIssue{Field: "baseUrl", Code: "invalid_url", Message: "Dify API 地址无效。"})
		case !strings.HasSuffix(u.Path, "/v1"):
			issues = append(issues, kp.ValidationIssue{Field: "baseUrl", Code: "missing_v1_suffix", Message: "Dify API 地址必须以 /v1 结尾。"})
		}
	}
	if !req.HasSecret("datasetApiKey") {
		issues = append(issues, kp.ValidationIssue{Field: "datasetApiKey", Code: "required", Message: "必须配置独立的 Dify 知识库 Dataset API Key（不可复用工作流密钥）。"})
	} else if raw, ok := req.Secrets["datasetApiKey"]; ok && !validAPIKey(raw) {
		issues = append(issues, kp.ValidationIssue{Field: "datasetApiKey", Code: "invalid_secret", Message: "Dify 知识库 API Key 格式无效。"})
	}
	if len(issues) > 0 {
		return kp.ValidateConnectionResult{Valid: false, Issues: issues}, nil
	}
	return kp.ValidateConnectionResult{Valid: true}, nil
}

type kbClient struct {
	egress           *kpegress.Client
	apiKey           string
	defaultDatasetID string
}

type kbOutcome struct {
	httpStatus int
	ambiguous  bool
	rejected   bool
	errCode    string
	summary    string
}

func (p *difyKnowledgeProvider) newClient(rawConfig json.RawMessage, secrets map[string]string, proxyURL string) (*kbClient, error) {
	var cfg difyKnowledgeConfig
	if err := kp.DecodeStrictWithLimit(rawConfig, &cfg, maxFrameBytes); err != nil {
		return nil, kp.NewProviderError(kp.CodeInvalidInput, "invalid Dify knowledge config")
	}
	apiKey := secrets["datasetApiKey"]
	if !validAPIKey(apiKey) {
		return nil, kp.NewProviderError(kp.CodeAuthFailed, "missing or invalid isolated datasetApiKey secret")
	}
	baseURL := strings.TrimSpace(cfg.BaseURL)
	parsed, _, err := kpegress.ParseEndpointURL(baseURL, cfg.AllowLoopbackHTTP)
	if err != nil {
		if errors.Is(err, kpegress.ErrSSRFBlocked) {
			return nil, kp.NewProviderError(kp.CodeSSRFBlocked, "target Dify knowledge endpoint is blocked by SSRF boundary")
		}
		return nil, kp.NewProviderError(kp.CodeInvalidInput, "invalid Dify baseUrl")
	}
	if !strings.HasSuffix(parsed.Path, "/v1") {
		return nil, kp.NewProviderError(kp.CodeInvalidInput, "Dify baseUrl must end in /v1")
	}
	client, err := kpegress.NewClient(kpegress.Config{
		BaseURL:           baseURL,
		AllowLoopbackHTTP: cfg.AllowLoopbackHTTP,
		ProxyURL:          proxyURL,
		Timeout:           25 * time.Second,
		Secrets:           secrets,
		LookupNetIP:       p.lookupNetIP,
		DialRaw:           p.dialRaw,
	})
	if err != nil {
		if errors.Is(err, kpegress.ErrSSRFBlocked) {
			return nil, kp.NewProviderError(kp.CodeSSRFBlocked, "target Dify knowledge endpoint is blocked by SSRF boundary")
		}
		return nil, kp.NewProviderError(kp.CodeInvalidInput, "cannot initialize Dify knowledge egress client")
	}
	return &kbClient{egress: client, apiKey: apiKey, defaultDatasetID: strings.TrimSpace(cfg.DefaultDatasetID)}, nil
}

func (c *kbClient) doJSON(ctx context.Context, method, route string, query url.Values, payload any) (object, kbOutcome, error) {
	endpoint := c.egress.EndpointURL(route, query)
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, kbOutcome{rejected: true, errCode: kp.CodeInvalidInput, summary: "cannot encode Dify knowledge request"}, nil
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, kbOutcome{rejected: true, errCode: kp.CodeInvalidInput, summary: "invalid Dify knowledge HTTP request"}, nil
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil
	}
	res, err := c.egress.Do(req)
	if err != nil {
		if errors.Is(err, kpegress.ErrSSRFBlocked) {
			return nil, kbOutcome{}, kp.NewProviderError(kp.CodeSSRFBlocked, "target Dify knowledge endpoint is blocked by SSRF boundary")
		}
		return nil, kbOutcome{ambiguous: true, errCode: kp.CodeUnavailable, summary: "Dify knowledge request could not be confirmed; do not resend automatically"}, nil
	}
	code := res.StatusCode
	if code == http.StatusNoContent {
		_, _ = c.egress.ReadBody(res, 1024)
		return object{"result": "success"}, kbOutcome{httpStatus: code}, nil
	}
	if code < 200 || code >= 300 {
		rawErr, _ := c.egress.ReadBody(res, 16<<10)
		return nil, c.classifyHTTPFailure(code, rawErr), nil
	}
	raw, readErr := c.egress.ReadBody(res, maxBodyBytes)
	if readErr != nil {
		return nil, kbOutcome{httpStatus: code, ambiguous: true, errCode: kp.CodeUnavailable, summary: "Malformed or oversized Dify knowledge response"}, nil
	}
	var doc object
	if kp.DecodeStrictWithLimit(raw, &doc, maxBodyBytes) != nil || doc == nil {
		return nil, kbOutcome{httpStatus: code, ambiguous: true, errCode: kp.CodeUnavailable, summary: "Malformed or non-canonical JSON returned by Dify knowledge API"}, nil
	}
	scrubbed, _ := c.egress.ScrubValue(doc).(object)
	return scrubbed, kbOutcome{httpStatus: code}, nil
}

func (c *kbClient) classifyHTTPFailure(code int, rawErr []byte) kbOutcome {
	snippet := c.egress.RedactText(extractErrorMessage(rawErr), kp.MaxErrorMsgBytes)
	withSnippet := func(prefix string) string {
		if snippet == "" {
			return prefix
		}
		return c.egress.RedactText(prefix+": "+snippet, kp.MaxErrorMsgBytes)
	}
	switch {
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return kbOutcome{httpStatus: code, rejected: true, errCode: kp.CodeAuthFailed, summary: withSnippet(fmt.Sprintf("Dify knowledge rejected authentication (HTTP %d)", code))}
	case code == http.StatusNotFound:
		return kbOutcome{httpStatus: code, rejected: true, errCode: kp.CodeNotFound, summary: withSnippet(fmt.Sprintf("Dify knowledge resource not found (HTTP %d)", code))}
	case code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests:
		return kbOutcome{httpStatus: code, rejected: true, errCode: kp.CodeInvalidInput, summary: withSnippet(fmt.Sprintf("Dify knowledge rejected request (HTTP %d)", code))}
	case code == http.StatusTooManyRequests:
		return kbOutcome{httpStatus: code, ambiguous: true, errCode: kp.CodeRateLimited, summary: fmt.Sprintf("Dify knowledge rate-limited request (HTTP %d); remote outcome unknown", code)}
	case code >= 300 && code < 400:
		return kbOutcome{httpStatus: code, ambiguous: true, errCode: kp.CodeUnavailable, summary: fmt.Sprintf("Dify knowledge redirect (HTTP %d) blocked; remote outcome unknown", code)}
	default:
		return kbOutcome{httpStatus: code, ambiguous: true, errCode: kp.CodeUnavailable, summary: withSnippet(fmt.Sprintf("Dify knowledge returned ambiguous HTTP %d", code))}
	}
}

func (p *difyKnowledgeProvider) TestConnection(ctx context.Context, req kp.TestConnectionRequest) (kp.TestConnectionResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.TestConnectionResult{}, err
	}
	started := p.nowUTC()
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/datasets", url.Values{"page": {"1"}, "limit": {"1"}}, nil)
	if err != nil {
		return kp.TestConnectionResult{}, err
	}
	latency := max(p.nowUTC().Sub(started).Milliseconds(), 0)
	if doc == nil {
		return kp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latency,
			ErrorCode:    outcome.errCode,
			ErrorSummary: outcome.summary,
			Retryable:    outcome.ambiguous && !outcome.rejected,
		}, nil
	}
	total := nonNegInt(doc["total"])
	return kp.TestConnectionResult{
		OK:           true,
		Summary:      sanitizeSingleLine(fmt.Sprintf("已连接到 Dify 知识库服务（可见 %d 个数据集）", total), kp.MaxSummaryBytes),
		LatencyMS:    latency,
		AccountLabel: c.egress.BaseURL().Host,
	}, nil
}

func (p *difyKnowledgeProvider) ListDatasets(ctx context.Context, req kp.ListDatasetsRequest) (kp.ListDatasetsResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.ListDatasetsResult{}, err
	}
	page, err := decodePageCursor(req.Cursor)
	if err != nil {
		return kp.ListDatasetsResult{}, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultPageLimit
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}
	q := url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(limit)}}
	if kw := sanitizeSingleLine(req.Filters["query"], 256); kw != "" {
		q.Set("keyword", kw)
	}
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/datasets", q, nil)
	if err != nil {
		return kp.ListDatasetsResult{}, err
	}
	if doc == nil {
		return kp.ListDatasetsResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rows, ok := doc["data"].([]any)
	if !ok {
		return kp.ListDatasetsResult{}, kp.NewProviderError(kp.CodeUnavailable, "Dify list_datasets missing data array")
	}
	datasets := make([]kp.DatasetSummary, 0, len(rows))
	for _, raw := range rows {
		item := obj(raw)
		id := sanitizeSingleLine(str(item["id"]), 128)
		name := sanitizeSingleLine(str(item["name"]), 256)
		if !safeIDRe.MatchString(id) || name == "" {
			continue
		}
		datasets = append(datasets, kp.DatasetSummary{
			DatasetRef:     id,
			Name:           name,
			Description:    sanitizeSingleLine(str(item["description"]), kp.MaxDescriptionBytes),
			Profile:        sanitizeSingleLine(str(item["indexing_technique"]), 64),
			EmbeddingModel: sanitizeSingleLine(str(item["embedding_model"]), 256),
			DocumentCount:  nonNegInt(item["document_count"]),
			ChunkCount:     nonNegInt(item["word_count"]),
			UpdatedAt:      unixSecondsToRFC3339(nonNegInt64(item["updated_at"])),
		})
	}
	var nextCursor string
	if hasMore, _ := doc["has_more"].(bool); hasMore {
		nextCursor = encodePageCursor(page + 1)
	}
	var totalPtr *int
	if t, ok := parseOptionalInt(doc["total"]); ok && t >= 0 {
		totalPtr = &t
	}
	return kp.ListDatasetsResult{Datasets: datasets, NextCursor: nextCursor, Total: totalPtr}, nil
}

func (p *difyKnowledgeProvider) GetDataset(ctx context.Context, req kp.GetDatasetRequest) (kp.DatasetDetail, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.DatasetDetail{}, err
	}
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/datasets/"+url.PathEscape(req.DatasetRef), nil, nil)
	if err != nil {
		return kp.DatasetDetail{}, err
	}
	if doc == nil {
		return kp.DatasetDetail{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	name := sanitizeSingleLine(str(doc["name"]), 256)
	if name == "" {
		return kp.DatasetDetail{}, kp.NewProviderError(kp.CodeUnavailable, "Dify dataset detail missing name")
	}
	return kp.DatasetDetail{
		DatasetRef:     req.DatasetRef,
		Name:           name,
		Description:    sanitizeSingleLine(str(doc["description"]), kp.MaxDescriptionBytes),
		Profile:        sanitizeSingleLine(str(doc["indexing_technique"]), 128),
		EmbeddingModel: sanitizeSingleLine(str(doc["embedding_model"]), 256),
		ChunkMethod:    sanitizeSingleLine(str(doc["doc_form"]), 128),
		DocumentCount:  nonNegInt(doc["document_count"]),
		ChunkCount:     nonNegInt(doc["word_count"]),
		UpdatedAt:      unixSecondsToRFC3339(nonNegInt64(doc["updated_at"])),
	}, nil
}

func (p *difyKnowledgeProvider) ListDocuments(ctx context.Context, req kp.ListDocumentsRequest) (kp.ListDocumentsResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.ListDocumentsResult{}, err
	}
	page, err := decodePageCursor(req.Cursor)
	if err != nil {
		return kp.ListDocumentsResult{}, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultPageLimit
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}
	q := url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(limit)}}
	if kw := sanitizeSingleLine(req.Filters["query"], 256); kw != "" {
		q.Set("keyword", kw)
	}
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/datasets/"+url.PathEscape(req.DatasetRef)+"/documents", q, nil)
	if err != nil {
		return kp.ListDocumentsResult{}, err
	}
	if doc == nil {
		return kp.ListDocumentsResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rows, ok := doc["data"].([]any)
	if !ok {
		return kp.ListDocumentsResult{}, kp.NewProviderError(kp.CodeUnavailable, "Dify list_documents missing data array")
	}
	docs := make([]kp.DocumentSummary, 0, len(rows))
	for _, raw := range rows {
		item := obj(raw)
		id := sanitizeSingleLine(str(item["id"]), 128)
		title := sanitizeSingleLine(str(item["name"]), 256)
		if !safeIDRe.MatchString(id) || title == "" {
			continue
		}
		var enabled *bool
		if b, ok := item["enabled"].(bool); ok {
			enabled = &b
		}
		docs = append(docs, kp.DocumentSummary{
			DocumentID:  id,
			Title:       title,
			ChunkCount:  nonNegInt(item["tokens"]),
			ParseStatus: mapDifyIndexingStatus(str(item["indexing_status"])),
			Enabled:     enabled,
			Version:     sanitizeSingleLine(str(item["batch"]), 128),
			UpdatedAt:   unixSecondsToRFC3339(nonNegInt64(item["created_at"])),
		})
	}
	var nextCursor string
	if hasMore, _ := doc["has_more"].(bool); hasMore {
		nextCursor = encodePageCursor(page + 1)
	}
	var totalPtr *int
	if t, ok := parseOptionalInt(doc["total"]); ok && t >= 0 {
		totalPtr = &t
	}
	return kp.ListDocumentsResult{Documents: docs, NextCursor: nextCursor, Total: totalPtr}, nil
}

func (p *difyKnowledgeProvider) GetDocument(ctx context.Context, req kp.GetDocumentRequest) (kp.DocumentDetail, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.DocumentDetail{}, err
	}
	route := "/datasets/" + url.PathEscape(req.DatasetRef) + "/documents/" + url.PathEscape(req.DocumentID)
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, route, nil, nil)
	if err != nil {
		return kp.DocumentDetail{}, err
	}
	if doc == nil {
		return kp.DocumentDetail{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	title := sanitizeSingleLine(str(doc["name"]), 256)
	if title == "" {
		return kp.DocumentDetail{}, kp.NewProviderError(kp.CodeUnavailable, "Dify document detail missing name")
	}
	var enabled *bool
	if b, ok := doc["enabled"].(bool); ok {
		enabled = &b
	}
	return kp.DocumentDetail{
		DocumentID:   req.DocumentID,
		DatasetRef:   req.DatasetRef,
		Title:        title,
		ChunkCount:   nonNegInt(doc["segment_count"]),
		ParseStatus:  mapDifyIndexingStatus(str(doc["indexing_status"])),
		ParseMessage: c.egress.RedactText(str(doc["error"]), kp.MaxErrorMsgBytes),
		Enabled:      enabled,
		Version:      sanitizeSingleLine(str(doc["batch"]), 128),
		UpdatedAt:    unixSecondsToRFC3339(nonNegInt64(doc["updated_at"])),
	}, nil
}
