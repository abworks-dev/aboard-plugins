package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	wpegress "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/egress"
)

type difyWorkflowConfig struct {
	BaseURL           string `json:"baseUrl"`
	AllowLoopbackHTTP bool   `json:"allowLoopbackHttp,omitempty"`
}

type difyWorkflowProvider struct {
	lookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	dialRaw     func(ctx context.Context, network, pinnedAddress string) (net.Conn, error)
	now         func() time.Time
}

var (
	_ wp.Provider          = (*difyWorkflowProvider)(nil)
	_ wp.WorkflowGetter    = (*difyWorkflowProvider)(nil)
	_ wp.InputSchemaGetter = (*difyWorkflowProvider)(nil)
	_ wp.RunGetter         = (*difyWorkflowProvider)(nil)
	_ wp.RunLister         = (*difyWorkflowProvider)(nil)
	_ wp.RunCanceler       = (*difyWorkflowProvider)(nil)
)

func newDifyWorkflowProvider() *difyWorkflowProvider {
	return &difyWorkflowProvider{now: time.Now}
}

func (p *difyWorkflowProvider) nowUTC() time.Time {
	if p != nil && p.now != nil {
		return p.now().UTC()
	}
	return time.Now().UTC()
}

func (p *difyWorkflowProvider) Describe() wp.ProviderDescriptor {
	return wp.ProviderDescriptor{
		Contract:     wp.Contract,
		ProviderType: "dify",
		DisplayName:  "Dify 工作流服务（双域同源包）",
		Description:  "通过独立工作流密钥槽位连接已发布的 Dify 工作流应用，支持表单转换、同步与流式运行、历史查询与任务停止。",
		TopologyMode: wp.TopologySingleApp,
		Capabilities: []wp.Capability{
			wp.CapabilityGetWorkflow,
			wp.CapabilityInputSchema,
			wp.CapabilityGetRun,
			wp.CapabilityListRuns,
			wp.CapabilityCancelRun,
			wp.CapabilityStreamingEvents,
		},
		DispatchModes: []wp.DispatchMode{wp.DispatchSync, wp.DispatchStream},
		ConnectionConfigSchema: wp.OptionsSchema{
			Type: "object",
			Properties: map[string]wp.OptionProperty{
				"baseUrl": {
					Type:        "string",
					Title:       "Dify API 地址",
					Description: "以 /v1 结尾的 Dify 工作流接口地址（云端默认为 https://api.dify.ai/v1）。",
					Placeholder: "https://api.dify.ai/v1",
					MaxLength:   2048,
					UIWidget:    wp.WidgetURL,
					Order:       1,
				},
				"allowLoopbackHttp": {
					Type:        "boolean",
					Title:       "允许本机回环 HTTP",
					Description: "仅用于本机自托管 Dify 或离线验证，开启后允许访问字面回环地址。",
					Default:     false,
					UIWidget:    wp.WidgetSwitch,
					Order:       2,
				},
			},
			Required:             []string{"baseUrl"},
			AdditionalProperties: false,
		},
		// D4: Strictly isolated workflow domain secret slot (never reuses datasetApiKey!).
		SecretFields: []wp.FieldSpec{
			{
				Key:         "workflowApiKey",
				Label:       "Dify 工作流应用 API Key",
				Type:        "secret",
				Required:    true,
				UIWidget:    wp.WidgetPassword,
				Placeholder: "请输入 Dify 工作流专属 API Key",
				Description: "仅用于 workflow.provider 能力域调用 Dify Workflow API，与知识库密钥严格分槽隔离。",
			},
		},
		ListRunFilters: []wp.FilterSpec{
			{Key: "keyword", Label: "关键词", Type: "string", UIWidget: wp.WidgetInput, Placeholder: "按运行内容筛选"},
		},
	}
}

func (p *difyWorkflowProvider) ValidateConnection(_ context.Context, req wp.ValidateConnectionRequest) (wp.ValidateConnectionResult, error) {
	var cfg difyWorkflowConfig
	if err := wp.DecodeStrictWithLimit(req.Config, &cfg, maxFrameBytes); err != nil {
		return wp.ValidateConnectionResult{
			Valid:  false,
			Issues: []wp.ValidationIssue{{Field: "config", Code: "invalid_format", Message: "Dify 工作流连接配置格式无效。"}},
		}, nil
	}
	var issues []wp.ValidationIssue
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		issues = append(issues, wp.ValidationIssue{Field: "baseUrl", Code: "required", Message: "必须填写 Dify 接口地址。"})
	} else {
		u, _, err := wpegress.ParseEndpointURL(baseURL, cfg.AllowLoopbackHTTP)
		switch {
		case errors.Is(err, wpegress.ErrSSRFBlocked):
			issues = append(issues, wp.ValidationIssue{Field: "baseUrl", Code: "blocked_endpoint", Message: "目标地址受安全出网策略拦截。"})
		case err != nil:
			issues = append(issues, wp.ValidationIssue{Field: "baseUrl", Code: "invalid_url", Message: "Dify 接口地址格式无效。"})
		case !strings.HasSuffix(u.Path, "/v1"):
			issues = append(issues, wp.ValidationIssue{Field: "baseUrl", Code: "missing_v1_suffix", Message: "Dify 接口地址必须以 /v1 结尾。"})
		}
	}
	if !req.HasSecret("workflowApiKey") {
		issues = append(issues, wp.ValidationIssue{Field: "workflowApiKey", Code: "required", Message: "必须配置独立的 Dify 工作流应用 API Key（不可复用知识库密钥）。"})
	} else if raw, ok := req.Secrets["workflowApiKey"]; ok && !validAPIKey(raw) {
		issues = append(issues, wp.ValidationIssue{Field: "workflowApiKey", Code: "invalid_secret", Message: "Dify 工作流应用 API Key 格式无效。"})
	}
	if len(issues) > 0 {
		return wp.ValidateConnectionResult{Valid: false, Issues: issues}, nil
	}
	return wp.ValidateConnectionResult{Valid: true}, nil
}

type wfClient struct {
	egress *wpegress.Client
	apiKey string
}

type wfOutcome struct {
	httpStatus int
	ambiguous  bool
	rejected   bool
	errCode    string
	summary    string
}

func (p *difyWorkflowProvider) newClient(rawConfig json.RawMessage, secrets map[string]string, proxyURL string) (*wfClient, error) {
	var cfg difyWorkflowConfig
	if err := wp.DecodeStrictWithLimit(rawConfig, &cfg, maxFrameBytes); err != nil {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "invalid Dify workflow config")
	}
	apiKey := secrets["workflowApiKey"]
	if !validAPIKey(apiKey) {
		return nil, wp.NewProviderError(wp.CodeAuthFailed, "missing or invalid isolated workflowApiKey secret")
	}
	baseURL := strings.TrimSpace(cfg.BaseURL)
	parsed, _, err := wpegress.ParseEndpointURL(baseURL, cfg.AllowLoopbackHTTP)
	if err != nil {
		if errors.Is(err, wpegress.ErrSSRFBlocked) {
			return nil, wp.NewProviderError(wp.CodeSSRFBlocked, "target Dify workflow endpoint is blocked by SSRF boundary")
		}
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "invalid Dify baseUrl")
	}
	if !strings.HasSuffix(parsed.Path, "/v1") {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "Dify baseUrl must end in /v1")
	}
	client, err := wpegress.NewClient(wpegress.Config{
		BaseURL:           baseURL,
		AllowLoopbackHTTP: cfg.AllowLoopbackHTTP,
		ProxyURL:          proxyURL,
		Timeout:           25 * time.Second,
		Secrets:           secrets,
		LookupNetIP:       p.lookupNetIP,
		DialRaw:           p.dialRaw,
	})
	if err != nil {
		if errors.Is(err, wpegress.ErrSSRFBlocked) {
			return nil, wp.NewProviderError(wp.CodeSSRFBlocked, "target Dify workflow endpoint is blocked by SSRF boundary")
		}
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "cannot initialize Dify workflow egress client")
	}
	return &wfClient{egress: client, apiKey: apiKey}, nil
}

func (c *wfClient) send(ctx context.Context, route string, query url.Values, payload object, stream bool) (*http.Response, wfOutcome, error) {
	endpoint := c.egress.EndpointURL(route, query)
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, wfOutcome{rejected: true, errCode: wp.CodeInvalidInput, summary: "cannot encode Dify workflow request"}, nil
		}
		body = bytes.NewReader(raw)
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, wfOutcome{rejected: true, errCode: wp.CodeInvalidInput, summary: "invalid Dify workflow HTTP request"}, nil
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil
	}
	var res *http.Response
	if stream {
		res, err = c.egress.DoStream(req)
	} else {
		res, err = c.egress.Do(req)
	}
	if err != nil {
		if errors.Is(err, wpegress.ErrSSRFBlocked) {
			return nil, wfOutcome{}, wp.NewProviderError(wp.CodeSSRFBlocked, "target Dify workflow endpoint is blocked by SSRF boundary")
		}
		return nil, wfOutcome{ambiguous: true, errCode: wp.CodeUnavailable, summary: "Dify workflow request could not be confirmed; do not resend automatically"}, nil
	}
	code := res.StatusCode
	if code >= 200 && code < 300 {
		return res, wfOutcome{httpStatus: code}, nil
	}
	rawErr, _ := c.egress.ReadBody(res, 16<<10)
	snippet := c.egress.RedactText(extractErrorMessage(rawErr), wp.MaxErrorMsgBytes)
	switch {
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return nil, wfOutcome{httpStatus: code, rejected: true, errCode: wp.CodeAuthFailed, summary: c.egress.RedactText(fmt.Sprintf("Dify workflow rejected auth (HTTP %d): %s", code, snippet), wp.MaxErrorMsgBytes)}, nil
	case code == http.StatusNotFound:
		return nil, wfOutcome{httpStatus: code, rejected: true, errCode: wp.CodeNotFound, summary: c.egress.RedactText(fmt.Sprintf("Dify workflow resource not found (HTTP %d): %s", code, snippet), wp.MaxErrorMsgBytes)}, nil
	case code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests:
		return nil, wfOutcome{httpStatus: code, rejected: true, errCode: wp.CodeInvalidInput, summary: c.egress.RedactText(fmt.Sprintf("Dify workflow rejected request (HTTP %d): %s", code, snippet), wp.MaxErrorMsgBytes)}, nil
	case code == http.StatusTooManyRequests:
		return nil, wfOutcome{httpStatus: code, ambiguous: true, errCode: wp.CodeRateLimited, summary: fmt.Sprintf("Dify workflow rate-limited (HTTP %d); remote outcome unknown", code)}, nil
	default:
		return nil, wfOutcome{httpStatus: code, ambiguous: true, errCode: wp.CodeUnavailable, summary: c.egress.RedactText(fmt.Sprintf("Dify workflow returned ambiguous HTTP %d: %s", code, snippet), wp.MaxErrorMsgBytes)}, nil
	}
}

func (c *wfClient) fetch(ctx context.Context, route string, query url.Values, payload object) (object, wfOutcome, error) {
	res, outcome, err := c.send(ctx, route, query, payload, false)
	if err != nil || res == nil {
		return nil, outcome, err
	}
	raw, readErr := c.egress.ReadBody(res, maxBodyBytes)
	if readErr != nil {
		return nil, wfOutcome{httpStatus: outcome.httpStatus, ambiguous: true, errCode: wp.CodeUnavailable, summary: "Malformed or oversized Dify workflow response"}, nil
	}
	var doc object
	if wp.DecodeStrictWithLimit(raw, &doc, maxBodyBytes) != nil || doc == nil {
		return nil, wfOutcome{httpStatus: outcome.httpStatus, ambiguous: true, errCode: wp.CodeUnavailable, summary: "Malformed JSON returned by Dify workflow API"}, nil
	}
	scrubbed, _ := c.egress.ScrubValue(doc).(object)
	return scrubbed, outcome, nil
}

func (p *difyWorkflowProvider) TestConnection(ctx context.Context, req wp.TestConnectionRequest) (wp.TestConnectionResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.TestConnectionResult{}, err
	}
	started := p.nowUTC()
	doc, outcome, err := c.fetch(ctx, "/info", nil, nil)
	if err != nil {
		return wp.TestConnectionResult{}, err
	}
	latency := max(p.nowUTC().Sub(started).Milliseconds(), 0)
	if doc == nil {
		return wp.TestConnectionResult{OK: false, LatencyMS: latency, ErrorCode: outcome.errCode, ErrorSummary: outcome.summary, Retryable: outcome.ambiguous && !outcome.rejected}, nil
	}
	name := sanitizeSingleLine(str(doc["name"]), 160)
	mode := sanitizeSingleLine(str(doc["mode"]), 64)
	if name == "" || mode != "workflow" {
		return wp.TestConnectionResult{OK: false, LatencyMS: latency, ErrorCode: wp.CodeInvalidInput, ErrorSummary: "目标 Dify 应用不是 workflow 模式或缺少名称"}, nil
	}
	return wp.TestConnectionResult{OK: true, Summary: sanitizeSingleLine("已连接到 Dify 工作流应用「"+name+"」", wp.MaxSummaryBytes), AccountLabel: name, LatencyMS: latency}, nil
}

func (p *difyWorkflowProvider) GetWorkflow(ctx context.Context, req wp.GetWorkflowRequest) (wp.WorkflowDetail, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.WorkflowDetail{}, err
	}
	doc, outcome, err := c.fetch(ctx, "/info", nil, nil)
	if err != nil {
		return wp.WorkflowDetail{}, err
	}
	if doc == nil {
		return wp.WorkflowDetail{}, wp.NewProviderError(outcome.errCode, outcome.summary)
	}
	name := sanitizeSingleLine(str(doc["name"]), 256)
	if name == "" || sanitizeSingleLine(str(doc["mode"]), 64) != "workflow" {
		return wp.WorkflowDetail{}, wp.NewProviderError(wp.CodeInvalidInput, "target Dify app is not a workflow")
	}
	active := true
	return wp.WorkflowDetail{
		WorkflowRef:    req.WorkflowRef,
		Name:           name,
		Description:    sanitizeSingleLine(str(doc["description"]), wp.MaxDescriptionBytes),
		Version:        sanitizeSingleLine(str(doc["workflow_id"]), 128),
		VersionMatched: true,
		Active:         &active,
	}, nil
}

func (p *difyWorkflowProvider) GetInputSchema(ctx context.Context, req wp.GetInputSchemaRequest) (wp.InputSchemaResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.InputSchemaResult{}, err
	}
	doc, outcome, err := c.fetch(ctx, "/parameters", nil, nil)
	if err != nil {
		return wp.InputSchemaResult{}, err
	}
	if doc == nil {
		return wp.InputSchemaResult{}, wp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rawForm, ok := doc["user_input_form"].([]any)
	if !ok {
		return wp.InputSchemaResult{}, wp.NewProviderError(wp.CodeUnavailable, "missing Dify user_input_form")
	}
	schema := wp.EmptyOptionsSchema()
	for i, entry := range rawForm {
		item := obj(entry)
		for kind, v := range item {
			cfg := obj(v)
			variable := strings.TrimSpace(str(cfg["variable"]))
			if !schemaKeyRe.MatchString(variable) {
				continue
			}
			title := sanitizeSingleLine(str(cfg["label"]), 128)
			if title == "" {
				title = variable
			}
			prop := wp.OptionProperty{Type: "string", Title: title, UIWidget: wp.WidgetInput, Order: i + 1}
			switch strings.ToLower(kind) {
			case "paragraph":
				prop.UIWidget = wp.WidgetTextarea
			case "number":
				prop.Type = "number"
				prop.UIWidget = wp.WidgetNumber
			case "checkbox":
				prop.Type = "boolean"
				prop.UIWidget = wp.WidgetSwitch
			}
			schema.Properties[variable] = prop
			if reqBool, _ := cfg["required"].(bool); reqBool {
				schema.Required = append(schema.Required, variable)
			}
		}
	}
	return wp.InputSchemaResult{
		WorkflowRef:   req.WorkflowRef,
		Mode:          wp.InputSchemaJSONSchema,
		Schema:        &schema,
		DispatchModes: []wp.DispatchMode{wp.DispatchSync, wp.DispatchStream},
	}, nil
}

func (p *difyWorkflowProvider) ListRuns(ctx context.Context, req wp.ListRunsRequest) (wp.ListRunsResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.ListRunsResult{}, err
	}
	page, err := decodePageCursor(req.Cursor)
	if err != nil {
		return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeInvalidInput, "invalid pagination cursor")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultPageLimit
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}
	q := url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(limit)}}
	doc, outcome, err := c.fetch(ctx, "/workflows/logs", q, nil)
	if err != nil {
		return wp.ListRunsResult{}, err
	}
	if doc == nil {
		return wp.ListRunsResult{}, wp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rows, _ := doc["data"].([]any)
	runs := make([]wp.RunSummary, 0, len(rows))
	for _, item := range rows {
		r := obj(obj(item)["workflow_run"])
		id := str(r["id"])
		if !safeIDRe.MatchString(id) {
			continue
		}
		durMS := elapsedSecToMS(r["elapsed_time"])
		runs = append(runs, wp.RunSummary{
			ExternalRunID: id,
			WorkflowRef:   req.WorkflowRef,
			Version:       sanitizeSingleLine(str(r["version"]), 128),
			Status:        mapDifyWFStatus(str(r["status"])),
			StartedAt:     unixSecondsToRFC3339(nonNegInt64(r["created_at"])),
			FinishedAt:    unixSecondsToRFC3339(nonNegInt64(r["finished_at"])),
			DurationMS:    durMS,
		})
	}
	var nextCursor string
	if hasMore, _ := doc["has_more"].(bool); hasMore {
		nextCursor = encodePageCursor(page + 1)
	}
	return wp.ListRunsResult{Runs: runs, NextCursor: nextCursor}, nil
}

func elapsedSecToMS(v any) int64 {
	f, ok := parseOptionalFloat(v)
	if !ok || f <= 0 {
		return 0
	}
	return int64(math.Round(f * 1000))
}
