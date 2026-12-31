package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/egress"
)

type cozeEnvelope struct {
	Code      int64           `json:"code"`
	Msg       string          `json:"msg"`
	Data      json.RawMessage `json:"data"`
	ExecuteID string          `json:"execute_id,omitempty"`
	DebugURL  string          `json:"debug_url,omitempty"`
	Token     int64           `json:"token,omitempty"`
	Usage     *cozeUsage      `json:"usage,omitempty"`
}

type cozeUsage struct {
	InputCount  int64 `json:"input_count,omitempty"`
	OutputCount int64 `json:"output_count,omitempty"`
	TokenCount  int64 `json:"token_count,omitempty"`
}

type pageCursor struct {
	Page   int    `json:"p,omitempty"`
	Offset int    `json:"o,omitempty"`
	Source string `json:"s,omitempty"`
}

func encodeCursor(c pageCursor) string {
	raw, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeCursor(raw string) (pageCursor, error) {
	if strings.TrimSpace(raw) == "" {
		return pageCursor{Page: 1}, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil || len(decoded) > 256 {
		return pageCursor{}, wp.NewProviderError(wp.CodeInvalidInput, "分页游标格式无效。")
	}
	var c pageCursor
	if err := wp.DecodeStrictWithLimit(decoded, &c, 256); err != nil {
		return pageCursor{}, wp.NewProviderError(wp.CodeInvalidInput, "分页游标格式无效。")
	}
	if c.Page < 0 || c.Offset < 0 || c.Page > 100000 || c.Offset > 100000 {
		return pageCursor{}, wp.NewProviderError(wp.CodeInvalidInput, "分页游标超出有效范围。")
	}
	if c.Page == 0 {
		c.Page = 1
	}
	return c, nil
}

func (p *cozeProvider) doJSON(
	ctx context.Context,
	client *egress.Client,
	token string,
	method string,
	route string,
	query url.Values,
	body any,
) (int, *cozeEnvelope, map[string]any, error) {
	var bodyReader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, nil, wp.NewProviderError(wp.CodeInvalidInput, "无法序列化请求负载。")
		}
		bodyReader = bytes.NewReader(raw)
	}
	endpoint := client.EndpointURL(route, query)
	var req *http.Request
	var err error
	if bodyReader != nil {
		req, err = http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	} else {
		req, err = http.NewRequestWithContext(ctx, method, endpoint, nil)
	}
	if err != nil {
		return 0, nil, nil, wp.NewProviderError(wp.CodeInvalidInput, "无法构建远端请求。")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if bodyReader != nil {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	rawResp, readErr := client.ReadBody(resp, maxCozeResponseBytes)
	if readErr != nil {
		return resp.StatusCode, nil, nil, readErr
	}
	var rawMap map[string]any
	if len(bytes.TrimSpace(rawResp)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(rawResp))
		dec.UseNumber()
		if err := dec.Decode(&rawMap); err != nil {
			return resp.StatusCode, nil, nil, fmt.Errorf("malformed JSON response")
		}
	}
	var env cozeEnvelope
	if len(bytes.TrimSpace(rawResp)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(rawResp))
		dec.UseNumber()
		if err := dec.Decode(&env); err != nil {
			return resp.StatusCode, nil, rawMap, fmt.Errorf("malformed envelope response")
		}
	}
	return resp.StatusCode, &env, rawMap, nil
}

func isCozeAuthCode(code int64) bool {
	return code == 4100 || code == 4101 || code == 700012006 || code == 700012007
}

func isCozePermissionDenied(status int, code int64) bool {
	return status == http.StatusForbidden || code == 4101 || code == 700012007 || code == 4015
}

func isCozeNotFound(status int, code int64) bool {
	return status == http.StatusNotFound || code == 4200 || code == 4004
}

func isCozeClientRejection(status int, code int64) bool {
	if status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests {
		return true
	}
	return code >= 4000 && code < 5000 && code != 4008 && code != 4029
}

func cozeErrSummary(status int, env *cozeEnvelope, secrets map[string]string, fallback string) string {
	if env != nil && strings.TrimSpace(env.Msg) != "" {
		msg := sanitizeLine(env.Msg, secrets, 320)
		if msg != "" {
			if env.Code != 0 {
				return sanitizeLine(fmt.Sprintf("Coze 返回错误 %d：%s", env.Code, msg), secrets, wp.MaxErrorMsgBytes)
			}
			return msg
		}
	}
	if status > 0 {
		return fmt.Sprintf("%s（HTTP %d）", fallback, status)
	}
	return fallback
}

func (p *cozeProvider) TestConnection(ctx context.Context, req wp.TestConnectionRequest) (wp.TestConnectionResult, error) {
	started := p.now()
	client, parsed, token, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		var pErr *wp.ProviderError
		if errors.As(err, &pErr) {
			return wp.TestConnectionResult{
				OK:           false,
				ErrorCode:    pErr.Code,
				ErrorSummary: pErr.Message,
			}, nil
		}
		return wp.TestConnectionResult{
			OK:           false,
			ErrorCode:    wp.CodeInvalidInput,
			ErrorSummary: "连接配置校验失败。",
		}, nil
	}

	probe := func(route string, q url.Values) (int, *cozeEnvelope, error) {
		status, env, _, callErr := p.doJSON(ctx, client, token, http.MethodGet, route, q, nil)
		return status, env, callErr
	}

	var status int
	var env *cozeEnvelope
	var callErr error
	probeLabel := ""

	switch {
	case parsed.raw.SpaceID != "":
		q := url.Values{"workspace_id": {parsed.raw.SpaceID}, "page_num": {"1"}, "page_size": {"1"}}
		status, env, callErr = probe("/v1/workflows", q)
		probeLabel = "空间 " + parsed.raw.SpaceID
		if callErr == nil && isCozePermissionDenied(status, envCode(env)) && len(parsed.configured) > 0 {
			status, env, callErr = probe("/v1/workflows/"+url.PathEscape(parsed.configured[0].WorkflowID), nil)
			probeLabel = "预设工作流 " + parsed.configured[0].WorkflowID
		}
	case len(parsed.configured) > 0:
		status, env, callErr = probe("/v1/workflows/"+url.PathEscape(parsed.configured[0].WorkflowID), nil)
		probeLabel = "预设工作流 " + parsed.configured[0].WorkflowID
		if callErr == nil && isCozePermissionDenied(status, envCode(env)) {
			status, env, callErr = probe("/v1/workspaces", url.Values{"page_num": {"1"}, "page_size": {"1"}})
			probeLabel = "Coze 空间列表"
		}
	default:
		status, env, callErr = probe("/v1/workspaces", url.Values{"page_num": {"1"}, "page_size": {"1"}})
		probeLabel = "Coze 空间列表"
	}

	latencyMS := max(int64(0), p.now().Sub(started).Milliseconds())
	if callErr != nil {
		if errors.Is(callErr, egress.ErrSSRFBlocked) {
			return wp.TestConnectionResult{
				OK:           false,
				LatencyMS:    latencyMS,
				ErrorCode:    wp.CodeSSRFBlocked,
				ErrorSummary: "目标地址被安全策略拦截。",
			}, nil
		}
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latencyMS,
			ErrorCode:    wp.CodeUnavailable,
			ErrorSummary: "无法连接到 Coze 服务，请检查地址与网络连通性。",
			Retryable:    true,
		}, nil
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden || isCozeAuthCode(envCode(env)) {
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latencyMS,
			ErrorCode:    wp.CodeAuthFailed,
			ErrorSummary: cozeErrSummary(status, env, req.Secrets, "Coze 鉴权失败，请检查访问令牌权限"),
		}, nil
	}
	if status == http.StatusTooManyRequests {
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latencyMS,
			ErrorCode:    wp.CodeRateLimited,
			ErrorSummary: cozeErrSummary(status, env, req.Secrets, "Coze 请求过于频繁"),
			Retryable:    true,
		}, nil
	}
	if status < 200 || status >= 300 || envCode(env) != 0 {
		retryable := status >= 500 || status == http.StatusRequestTimeout
		code := wp.CodeUnavailable
		if !retryable && isCozeClientRejection(status, envCode(env)) {
			code = wp.CodeInvalidInput
		}
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latencyMS,
			ErrorCode:    code,
			ErrorSummary: cozeErrSummary(status, env, req.Secrets, "Coze 连通探测未通过"),
			Retryable:    retryable,
		}, nil
	}

	return wp.TestConnectionResult{
		OK:           true,
		LatencyMS:    latencyMS,
		AccountLabel: sanitizeLine(probeLabel, req.Secrets, 160),
		Summary:      sanitizeLine("已成功连接 Coze 服务（"+probeLabel+"）。", req.Secrets, wp.MaxSummaryBytes),
	}, nil
}

func envCode(env *cozeEnvelope) int64 {
	if env == nil {
		return -1
	}
	return env.Code
}

func parseCozeTimestamp(v any) string {
	switch x := v.(type) {
	case json.Number:
		if iv, err := x.Int64(); err == nil && iv > 0 {
			return unixToRFC3339(iv)
		}
	case float64:
		if x > 0 {
			return unixToRFC3339(int64(x))
		}
	case int64:
		if x > 0 {
			return unixToRFC3339(x)
		}
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return ""
		}
		if iv, err := strconv.ParseInt(s, 10, 64); err == nil && iv > 0 {
			return unixToRFC3339(iv)
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC().Format(time.RFC3339)
		}
	}
	return ""
}

func unixToRFC3339(raw int64) string {
	if raw > 1_000_000_000_000 {
		return time.UnixMilli(raw).UTC().Format(time.RFC3339)
	}
	return time.Unix(raw, 0).UTC().Format(time.RFC3339)
}

func strField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case string:
			if strings.TrimSpace(x) != "" {
				return strings.TrimSpace(x)
			}
		case json.Number:
			if strings.TrimSpace(x.String()) != "" {
				return strings.TrimSpace(x.String())
			}
		}
	}
	return ""
}

func intField(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case json.Number:
			if iv, err := x.Int64(); err == nil {
				return iv
			}
		case float64:
			return int64(x)
		case int64:
			return x
		case string:
			if iv, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
				return iv
			}
		}
	}
	return 0
}

func boolPtrField(m map[string]any, keys ...string) *bool {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		if b, ok := v.(bool); ok {
			val := b
			return &val
		}
	}
	return nil
}

func listConfiguredPage(list []configuredWorkflow, query string, offset, limit int, secrets map[string]string) wp.ListWorkflowsResult {
	q := strings.ToLower(strings.TrimSpace(query))
	matched := make([]wp.WorkflowSummary, 0, len(list))
	for _, wf := range list {
		if q != "" {
			hay := strings.ToLower(wf.WorkflowID + " " + wf.Name + " " + wf.Description)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		active := true
		matched = append(matched, wp.WorkflowSummary{
			WorkflowRef: wf.WorkflowID,
			Name:        sanitizeLine(wf.Name, secrets, 256),
			Description: sanitizeLine(wf.Description, secrets, wp.MaxDescriptionBytes),
			Version:     sanitizeLine(wf.Version, secrets, 128),
			Active:      &active,
		})
	}
	total := len(matched)
	if offset >= total {
		return wp.ListWorkflowsResult{Workflows: []wp.WorkflowSummary{}, Total: &total}
	}
	end := min(offset+limit, total)
	nextCursor := ""
	if end < total {
		nextCursor = encodeCursor(pageCursor{Offset: end, Source: "configured"})
	}
	return wp.ListWorkflowsResult{
		Workflows:  matched[offset:end],
		NextCursor: nextCursor,
		Total:      &total,
	}
}

func (p *cozeProvider) ListWorkflows(ctx context.Context, req wp.ListWorkflowsRequest) (wp.ListWorkflowsResult, error) {
	client, parsed, token, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.ListWorkflowsResult{}, err
	}
	cur, err := decodeCursor(req.Cursor)
	if err != nil {
		return wp.ListWorkflowsResult{}, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	keyword := strings.TrimSpace(req.Filters["query"])
	if keyword == "" {
		keyword = strings.TrimSpace(req.Filters["keyword"])
	}
	pubStatus := strings.TrimSpace(req.Filters["publishStatus"])

	if parsed.raw.SpaceID == "" || cur.Source == "configured" {
		return listConfiguredPage(parsed.configured, keyword, cur.Offset, limit, req.Secrets), nil
	}

	q := url.Values{
		"workspace_id": {parsed.raw.SpaceID},
		"page_num":     {strconv.Itoa(cur.Page)},
		"page_size":    {strconv.Itoa(limit)},
	}
	if pubStatus != "" && pubStatus != "all" {
		q.Set("publish_status", pubStatus)
	}

	status, env, _, callErr := p.doJSON(ctx, client, token, http.MethodGet, "/v1/workflows", q, nil)
	if callErr != nil {
		if len(parsed.configured) > 0 {
			return listConfiguredPage(parsed.configured, keyword, cur.Offset, limit, req.Secrets), nil
		}
		if errors.Is(callErr, egress.ErrSSRFBlocked) {
			return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeSSRFBlocked, "目标地址被安全策略拦截。")
		}
		return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeUnavailable, "拉取 Coze 工作流列表失败。")
	}
	if (isCozePermissionDenied(status, envCode(env)) || isCozeNotFound(status, envCode(env))) && len(parsed.configured) > 0 {
		return listConfiguredPage(parsed.configured, keyword, cur.Offset, limit, req.Secrets), nil
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden || isCozeAuthCode(envCode(env)) {
		return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeAuthFailed, cozeErrSummary(status, env, req.Secrets, "无权访问 Coze 工作流列表"))
	}
	if status < 200 || status >= 300 || envCode(env) != 0 {
		return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeUnavailable, cozeErrSummary(status, env, req.Secrets, "拉取 Coze 工作流列表失败"))
	}

	items, hasMore := extractCozeWorkflowItems(env.Data)
	qLower := strings.ToLower(keyword)
	workflows := make([]wp.WorkflowSummary, 0, len(items))
	for _, item := range items {
		wfID := strField(item, "workflow_id", "workflowId", "id")
		if !safeIDRe.MatchString(wfID) {
			continue
		}
		name := sanitizeLine(strField(item, "workflow_name", "name"), req.Secrets, 256)
		if name == "" {
			name = wfID
		}
		desc := sanitizeLine(strField(item, "description", "desc"), req.Secrets, wp.MaxDescriptionBytes)
		if qLower != "" {
			hay := strings.ToLower(wfID + " " + name + " " + desc)
			if !strings.Contains(hay, qLower) {
				continue
			}
		}
		updatedAt := parseCozeTimestamp(item["updated_at"])
		if updatedAt == "" {
			updatedAt = parseCozeTimestamp(item["created_at"])
		}
		version := sanitizeLine(strField(item, "version"), req.Secrets, 128)
		if version == "" {
			version = sanitizeLine(strField(item, "updated_at"), req.Secrets, 128)
		}
		workflows = append(workflows, wp.WorkflowSummary{
			WorkflowRef: wfID,
			Name:        name,
			Description: desc,
			Version:     version,
			Active:      boolPtrField(item, "published", "is_published", "active"),
			UpdatedAt:   updatedAt,
			ExternalURL: safeExternalURL(strField(item, "url", "debug_url"), req.Secrets),
		})
	}
	nextCursor := ""
	if hasMore {
		nextCursor = encodeCursor(pageCursor{Page: cur.Page + 1, Source: "remote"})
	}
	return wp.ListWorkflowsResult{
		Workflows:  workflows,
		NextCursor: nextCursor,
	}, nil
}

func extractCozeWorkflowItems(raw json.RawMessage) ([]map[string]any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&obj); err == nil && obj != nil {
		hasMore, _ := obj["has_more"].(bool)
		for _, k := range []string{"items", "workflow_list", "list", "workflows"} {
			if arr, ok := obj[k].([]any); ok {
				return toMapSlice(arr), hasMore
			}
		}
		return nil, hasMore
	}
	var arr []any
	dec2 := json.NewDecoder(bytes.NewReader(trimmed))
	dec2.UseNumber()
	if err := dec2.Decode(&arr); err == nil {
		return toMapSlice(arr), false
	}
	return nil, false
}

func toMapSlice(arr []any) []map[string]any {
	out := make([]map[string]any, 0, len(arr))
	for _, elem := range arr {
		if m, ok := elem.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func (p *cozeProvider) fetchWorkflowDetail(ctx context.Context, client *egress.Client, parsed parsedConfig, token, workflowRef string, secrets map[string]string) (map[string]any, *configuredWorkflow, error) {
	if !safeIDRe.MatchString(workflowRef) {
		return nil, nil, wp.NewProviderError(wp.CodeInvalidInput, "Coze 工作流标识格式无效。")
	}
	cfgWF, hasCfg := findConfiguredWorkflow(parsed.configured, workflowRef)
	status, env, _, callErr := p.doJSON(ctx, client, token, http.MethodGet, "/v1/workflows/"+url.PathEscape(workflowRef), nil, nil)
	if callErr != nil {
		if hasCfg {
			return nil, &cfgWF, nil
		}
		if errors.Is(callErr, egress.ErrSSRFBlocked) {
			return nil, nil, wp.NewProviderError(wp.CodeSSRFBlocked, "目标地址被安全策略拦截。")
		}
		return nil, nil, wp.NewProviderError(wp.CodeUnavailable, "查询 Coze 工作流详情失败。")
	}
	if status == http.StatusUnauthorized || isCozeAuthCode(envCode(env)) {
		if isCozePermissionDenied(status, envCode(env)) && hasCfg {
			return nil, &cfgWF, nil
		}
		return nil, nil, wp.NewProviderError(wp.CodeAuthFailed, cozeErrSummary(status, env, secrets, "Coze 鉴权失败"))
	}
	if (isCozePermissionDenied(status, envCode(env)) || isCozeNotFound(status, envCode(env))) && hasCfg {
		return nil, &cfgWF, nil
	}
	if isCozeNotFound(status, envCode(env)) {
		return nil, nil, wp.NewProviderError(wp.CodeNotFound, "未找到指定的 Coze 工作流。")
	}
	if status < 200 || status >= 300 || envCode(env) != 0 {
		return nil, nil, wp.NewProviderError(wp.CodeUnavailable, cozeErrSummary(status, env, secrets, "查询 Coze 工作流详情失败"))
	}
	var data map[string]any
	if len(bytes.TrimSpace(env.Data)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(env.Data))
		dec.UseNumber()
		_ = dec.Decode(&data)
	}
	var cfgPtr *configuredWorkflow
	if hasCfg {
		cfgPtr = &cfgWF
	}
	return data, cfgPtr, nil
}

func (p *cozeProvider) GetWorkflow(ctx context.Context, req wp.GetWorkflowRequest) (wp.WorkflowDetail, error) {
	client, parsed, token, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.WorkflowDetail{}, err
	}
	data, cfgWF, err := p.fetchWorkflowDetail(ctx, client, parsed, token, req.WorkflowRef, req.Secrets)
	if err != nil {
		return wp.WorkflowDetail{}, err
	}

	detailObj := data
	if nested, ok := data["workflow_detail"].(map[string]any); ok && nested != nil {
		detailObj = nested
	}

	name := sanitizeLine(strField(detailObj, "workflow_name", "name"), req.Secrets, 256)
	desc := sanitizeLine(strField(detailObj, "description", "desc"), req.Secrets, wp.MaxDescriptionBytes)
	version := sanitizeLine(strField(detailObj, "version"), req.Secrets, 128)
	if version == "" {
		version = sanitizeLine(strField(detailObj, "updated_at"), req.Secrets, 128)
	}
	updatedAt := parseCozeTimestamp(detailObj["updated_at"])
	if updatedAt == "" {
		updatedAt = parseCozeTimestamp(detailObj["created_at"])
	}
	extURL := safeExternalURL(strField(detailObj, "url", "debug_url"), req.Secrets)
	active := boolPtrField(detailObj, "published", "is_published", "active")

	if cfgWF != nil {
		if name == "" {
			name = sanitizeLine(cfgWF.Name, req.Secrets, 256)
		}
		if desc == "" {
			desc = sanitizeLine(cfgWF.Description, req.Secrets, wp.MaxDescriptionBytes)
		}
		if version == "" {
			version = sanitizeLine(cfgWF.Version, req.Secrets, 128)
		}
	}
	if name == "" {
		name = req.WorkflowRef
	}
	versionMatched := req.ExpectedVersion == "" || (version != "" && version == req.ExpectedVersion)

	meta := map[string]string{}
	if appID := sanitizeLine(strField(detailObj, "app_id", "appId"), req.Secrets, 128); appID != "" {
		meta["appId"] = appID
	} else if cfgWF != nil && cfgWF.AppID != "" {
		meta["appId"] = cfgWF.AppID
	}
	if parsed.raw.SpaceID != "" {
		meta["spaceId"] = parsed.raw.SpaceID
	}
	if len(meta) == 0 {
		meta = nil
	}

	return wp.WorkflowDetail{
		WorkflowRef:    req.WorkflowRef,
		Name:           name,
		Description:    desc,
		Version:        version,
		VersionMatched: versionMatched,
		Active:         active,
		UpdatedAt:      updatedAt,
		Triggers: []wp.WorkflowTrigger{
			{
				Name:        "Coze Workflow API",
				Kind:        "api",
				Path:        "/v1/workflow/run",
				HTTPMethod:  "POST",
				AuthMode:    "bearer",
				Description: "支持同步、异步与 SSE 流式调用（含人工中断恢复）。",
			},
		},
		ExternalURL: extURL,
		Metadata:    meta,
	}, nil
}

func (p *cozeProvider) GetInputSchema(ctx context.Context, req wp.GetInputSchemaRequest) (wp.InputSchemaResult, error) {
	client, parsed, token, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.InputSchemaResult{}, err
	}
	data, cfgWF, err := p.fetchWorkflowDetail(ctx, client, parsed, token, req.WorkflowRef, req.Secrets)
	if err != nil {
		return wp.InputSchemaResult{}, err
	}

	version := ""
	if detailObj, ok := data["workflow_detail"].(map[string]any); ok && detailObj != nil {
		version = sanitizeLine(strField(detailObj, "version", "updated_at"), req.Secrets, 128)
	} else if data != nil {
		version = sanitizeLine(strField(data, "version", "updated_at"), req.Secrets, 128)
	}
	if version == "" && cfgWF != nil {
		version = sanitizeLine(cfgWF.Version, req.Secrets, 128)
	}

	schema := translateCozeParameters(data, cfgWF, req.Secrets)
	return wp.InputSchemaResult{
		WorkflowRef:   req.WorkflowRef,
		Version:       version,
		Mode:          wp.InputSchemaJSONSchema,
		Schema:        &schema,
		DispatchModes: []wp.DispatchMode{wp.DispatchSync, wp.DispatchStream, wp.DispatchAsync},
	}, nil
}

func translateCozeParameters(data map[string]any, cfgWF *configuredWorkflow, secrets map[string]string) wp.OptionsSchema {
	schema := wp.EmptyOptionsSchema()
	order := 1
	addParam := func(name, title, rawType, desc string, required bool, widget string, enumVals []string, defVal any) {
		if len(schema.Properties) >= wp.MaxSchemaProperties {
			return
		}
		name = strings.TrimSpace(name)
		if !paramKeyRe.MatchString(name) {
			return
		}
		low := strings.ToLower(name)
		for existing := range schema.Properties {
			if strings.ToLower(existing) == low {
				return
			}
		}
		prop := cozeParamToOptionProperty(name, title, rawType, desc, widget, enumVals, defVal, order, secrets)
		if prop.Validate() != nil {
			prop.Default = nil
			prop.Enum = nil
			if prop.Type == "enum" {
				prop.Type = "string"
			}
		}
		if prop.Validate() != nil {
			return
		}
		schema.Properties[name] = prop
		if required {
			schema.Required = append(schema.Required, name)
		}
		order++
	}

	// 1. Coze /v1/workflows/{id} returns data.input.parameters (map or array) or data.parameters.
	var rawParams any
	if data != nil {
		if inputObj, ok := data["input"].(map[string]any); ok && inputObj != nil {
			rawParams = inputObj["parameters"]
		}
		if rawParams == nil {
			rawParams = data["parameters"]
		}
	}

	switch params := rawParams.(type) {
	case map[string]any:
		keys := make([]string, 0, len(params))
		for k := range params {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			spec, ok := params[k].(map[string]any)
			if !ok {
				continue
			}
			reqFlag, _ := spec["required"].(bool)
			addParam(
				k,
				strField(spec, "title", "label"),
				strField(spec, "type", "input_type"),
				strField(spec, "description", "desc"),
				reqFlag,
				strField(spec, "uiWidget", "widget"),
				extractStringSlice(spec["enum"], secrets),
				spec["default_value"],
			)
		}
	case []any:
		for _, elem := range params {
			spec, ok := elem.(map[string]any)
			if !ok {
				continue
			}
			reqFlag, _ := spec["required"].(bool)
			defVal := spec["default_value"]
			if defVal == nil {
				defVal = spec["default"]
			}
			addParam(
				strField(spec, "name", "key"),
				strField(spec, "title", "label"),
				strField(spec, "type", "input_type"),
				strField(spec, "description", "desc"),
				reqFlag,
				strField(spec, "uiWidget", "widget"),
				extractStringSlice(spec["enum"], secrets),
				defVal,
			)
		}
	}

	// 2. Fallback to configuredWorkflowsJson parameters when remote detail lacks definitions.
	if len(schema.Properties) == 0 && cfgWF != nil {
		for _, param := range cfgWF.Parameters {
			addParam(param.Name, param.Title, param.Type, param.Description, param.Required, param.Widget, param.Enum, param.Default)
		}
	}
	return schema
}

func cozeParamToOptionProperty(name, title, rawType, desc, rawWidget string, enumVals []string, defVal any, order int, secrets map[string]string) wp.OptionProperty {
	cleanTitle := sanitizeLine(title, secrets, 128)
	if cleanTitle == "" {
		cleanTitle = sanitizeLine(name, secrets, 128)
	}
	cleanDesc := sanitizeLine(desc, secrets, 512)
	prop := wp.OptionProperty{
		Title:       cleanTitle,
		Description: cleanDesc,
		Order:       order,
	}

	switch strings.ToLower(strings.TrimSpace(rawType)) {
	case "integer", "int":
		prop.Type = "integer"
		prop.UIWidget = wp.WidgetNumber
	case "number", "float":
		prop.Type = "number"
		prop.UIWidget = wp.WidgetNumber
	case "boolean", "bool":
		prop.Type = "boolean"
		prop.UIWidget = wp.WidgetSwitch
	case "object", "array":
		prop.Type = "string"
		prop.UIWidget = wp.WidgetJSON
		prop.MaxLength = 65536
		if prop.Description == "" {
			prop.Description = "请输入 JSON 格式的结构化参数。"
		}
	case "file", "image", "audio", "video":
		prop.Type = "string"
		prop.UIWidget = wp.WidgetInput
		prop.MaxLength = 2048
		if prop.Description == "" {
			prop.Description = "请输入 Coze 文件 ID 或可访问的文件地址。"
		}
	default:
		prop.Type = "string"
		prop.MaxLength = 32768
		lowName := strings.ToLower(name)
		if strings.Contains(lowName, "prompt") || strings.Contains(lowName, "content") ||
			strings.Contains(lowName, "text") || strings.Contains(lowName, "body") ||
			strings.Contains(lowName, "query") {
			prop.UIWidget = wp.WidgetTextarea
		} else {
			prop.UIWidget = wp.WidgetInput
		}
	}

	if len(enumVals) > 0 && prop.Type == "string" {
		prop.Enum = enumVals
		prop.UIWidget = wp.WidgetSelect
	}
	if w := wp.UIWidget(strings.TrimSpace(rawWidget)); w != "" && w.Valid() {
		prop.UIWidget = w
	}
	if defVal != nil {
		prop.Default = coerceDefaultForProp(defVal, prop.Type)
	}
	return prop
}

func coerceDefaultForProp(val any, propType string) any {
	switch propType {
	case "string", "enum":
		if s, ok := val.(string); ok {
			return s
		}
	case "boolean":
		if b, ok := val.(bool); ok {
			return b
		}
	case "integer":
		switch x := val.(type) {
		case json.Number:
			if iv, err := x.Int64(); err == nil {
				return iv
			}
		case float64:
			return int64(x)
		case int64:
			return x
		case int:
			return x
		}
	case "number":
		switch x := val.(type) {
		case json.Number:
			if fv, err := x.Float64(); err == nil {
				return fv
			}
		case float64:
			return x
		case int:
			return float64(x)
		}
	}
	return nil
}

func extractStringSlice(raw any, secrets map[string]string) []string {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(arr))
	out := make([]string, 0, min(len(arr), 128))
	for _, elem := range arr {
		if len(out) >= 128 {
			break
		}
		s, ok := elem.(string)
		if !ok {
			continue
		}
		clean := sanitizeLine(s, secrets, 256)
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}
