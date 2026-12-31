package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/egress"
)

type pageCursor struct {
	Offset int `json:"o,omitempty"`
}

func encodeCursor(offset int) string {
	raw, err := json.Marshal(pageCursor{Offset: offset})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeCursor(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(trimmed)
	if err != nil || len(decoded) > 256 {
		return 0, wp.NewProviderError(wp.CodeInvalidInput, "分页游标格式无效。")
	}
	var c pageCursor
	if err := wp.DecodeStrictWithLimit(decoded, &c, 256); err != nil || c.Offset < 0 || c.Offset > 100000 {
		return 0, wp.NewProviderError(wp.CodeInvalidInput, "分页游标格式无效。")
	}
	return c.Offset, nil
}

func (p *comfyProvider) doJSON(
	ctx context.Context,
	client *egress.Client,
	token string,
	method string,
	route string,
	query url.Values,
	body any,
) (int, []byte, error) {
	var bodyReader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, wp.NewProviderError(wp.CodeInvalidInput, "无法序列化请求负载。")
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
		return 0, nil, wp.NewProviderError(wp.CodeInvalidInput, "无法构建 ComfyUI 请求。")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/json")
	if bodyReader != nil {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	rawResp, readErr := client.ReadBody(resp, maxComfyResponseBytes)
	if readErr != nil {
		return resp.StatusCode, nil, readErr
	}
	return resp.StatusCode, rawResp, nil
}

func decodeMap(raw []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, fmt.Errorf("malformed JSON object")
	}
	return obj, nil
}

func (p *comfyProvider) TestConnection(ctx context.Context, req wp.TestConnectionRequest) (wp.TestConnectionResult, error) {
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
			ErrorSummary: "ComfyUI 连接配置无效。",
		}, nil
	}

	status, raw, callErr := p.doJSON(ctx, client, token, http.MethodGet, "/system_stats", nil, nil)
	usedQueueFallback := false
	if callErr == nil && status == http.StatusNotFound {
		usedQueueFallback = true
		status, raw, callErr = p.doJSON(ctx, client, token, http.MethodGet, "/queue", nil, nil)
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
			ErrorSummary: "无法连接到 ComfyUI 服务，请确认实例已启动且地址可达。",
			Retryable:    true,
		}, nil
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latencyMS,
			ErrorCode:    wp.CodeAuthFailed,
			ErrorSummary: fmt.Sprintf("ComfyUI 反向代理鉴权未通过（HTTP %d）。", status),
		}, nil
	}
	if status < 200 || status >= 300 {
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latencyMS,
			ErrorCode:    wp.CodeUnavailable,
			ErrorSummary: fmt.Sprintf("ComfyUI 服务返回异常状态（HTTP %d）。", status),
			Retryable:    status >= 500 || status == http.StatusTooManyRequests || status == http.StatusRequestTimeout,
		}, nil
	}

	doc, decErr := decodeMap(raw)
	if decErr != nil {
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latencyMS,
			ErrorCode:    wp.CodeUnavailable,
			ErrorSummary: "ComfyUI 返回了非法的 JSON 响应。",
			Retryable:    true,
		}, nil
	}

	serverVer := ""
	summary := fmt.Sprintf("已连接到 ComfyUI 服务，已加载 %d 个工作流模板。", len(parsed.templates))
	if !usedQueueFallback {
		if sysObj, ok := doc["system"].(map[string]any); ok && sysObj != nil {
			if v, ok := sysObj["comfyui_version"].(string); ok {
				serverVer = sanitizeLine(v, req.Secrets, 128)
			}
			if serverVer != "" {
				summary = fmt.Sprintf("已连接到 ComfyUI %s，已加载 %d 个工作流模板。", serverVer, len(parsed.templates))
			}
		}
	} else {
		runningLen := len(asSlice(doc["queue_running"]))
		pendingLen := len(asSlice(doc["queue_pending"]))
		summary = fmt.Sprintf("已连接到 ComfyUI 队列服务（运行中 %d / 排队 %d），已加载 %d 个模板。", runningLen, pendingLen, len(parsed.templates))
	}

	return wp.TestConnectionResult{
		OK:            true,
		ServerVersion: serverVer,
		LatencyMS:     latencyMS,
		Summary:       sanitizeLine(summary, req.Secrets, wp.MaxSummaryBytes),
	}, nil
}

func (p *comfyProvider) ListWorkflows(_ context.Context, req wp.ListWorkflowsRequest) (wp.ListWorkflowsResult, error) {
	_, parsed, _, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.ListWorkflowsResult{}, err
	}
	offset, err := decodeCursor(req.Cursor)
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
	query := strings.ToLower(strings.TrimSpace(req.Filters["query"]))
	if query == "" {
		query = strings.ToLower(strings.TrimSpace(req.Filters["keyword"]))
	}

	matched := make([]wp.WorkflowSummary, 0, len(parsed.templates))
	for _, tpl := range parsed.templates {
		if query != "" {
			hay := strings.ToLower(tpl.ID + " " + tpl.Name + " " + tpl.Description + " " + strings.Join(tpl.Tags, " "))
			if !strings.Contains(hay, query) {
				continue
			}
		}
		active := true
		matched = append(matched, wp.WorkflowSummary{
			WorkflowRef: tpl.ID,
			Name:        sanitizeLine(tpl.Name, req.Secrets, 256),
			Description: sanitizeLine(tpl.Description, req.Secrets, wp.MaxDescriptionBytes),
			Version:     sanitizeLine(tpl.Version, req.Secrets, 128),
			Active:      &active,
			Tags:        sanitizeTags(tpl.Tags, req.Secrets),
		})
	}

	total := len(matched)
	if offset >= total {
		return wp.ListWorkflowsResult{Workflows: []wp.WorkflowSummary{}, Total: &total}, nil
	}
	end := min(offset+limit, total)
	nextCursor := ""
	if end < total {
		nextCursor = encodeCursor(end)
	}
	return wp.ListWorkflowsResult{
		Workflows:  matched[offset:end],
		NextCursor: nextCursor,
		Total:      &total,
	}, nil
}

func (p *comfyProvider) GetWorkflow(_ context.Context, req wp.GetWorkflowRequest) (wp.WorkflowDetail, error) {
	_, parsed, _, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.WorkflowDetail{}, err
	}
	tpl, ok := findTemplate(parsed.templates, req.WorkflowRef)
	if !ok {
		return wp.WorkflowDetail{}, wp.NewProviderError(wp.CodeNotFound, "未找到指定的 ComfyUI 模板。")
	}
	active := true
	version := sanitizeLine(tpl.Version, req.Secrets, 128)
	versionMatched := req.ExpectedVersion == "" || (version != "" && version == req.ExpectedVersion)
	return wp.WorkflowDetail{
		WorkflowRef:    tpl.ID,
		Name:           sanitizeLine(tpl.Name, req.Secrets, 256),
		Description:    sanitizeLine(tpl.Description, req.Secrets, wp.MaxDescriptionBytes),
		Version:        version,
		VersionMatched: versionMatched,
		Active:         &active,
		NodeCount:      len(tpl.Graph),
		Tags:           sanitizeTags(tpl.Tags, req.Secrets),
		Triggers: []wp.WorkflowTrigger{
			{
				Name:        "ComfyUI Prompt Queue",
				Kind:        "api",
				Path:        "/prompt",
				HTTPMethod:  "POST",
				Description: "将校验后的模板参数注入节点图并提交到 ComfyUI 执行队列。",
			},
		},
		Metadata: map[string]string{
			"bindingCount": fmt.Sprintf("%d", len(tpl.Bindings)),
			"nodeCount":    fmt.Sprintf("%d", len(tpl.Graph)),
		},
	}, nil
}

func (p *comfyProvider) GetInputSchema(ctx context.Context, req wp.GetInputSchemaRequest) (wp.InputSchemaResult, error) {
	client, parsed, token, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.InputSchemaResult{}, err
	}
	tpl, ok := findTemplate(parsed.templates, req.WorkflowRef)
	if !ok {
		return wp.InputSchemaResult{}, wp.NewProviderError(wp.CodeNotFound, "未找到指定的 ComfyUI 模板。")
	}

	// Best-effort live introspection from ComfyUI /object_info to populate
	// dynamic Checkpoint/Sampler dropdown enums, numeric bounds, and multiline widgets.
	var objectInfo map[string]any
	status, raw, callErr := p.doJSON(ctx, client, token, http.MethodGet, "/object_info", nil, nil)
	if callErr == nil && status >= 200 && status < 300 {
		if decoded, decErr := decodeMap(raw); decErr == nil {
			objectInfo = decoded
		}
	}

	schema := wp.EmptyOptionsSchema()
	for idx, b := range tpl.Bindings {
		if len(schema.Properties) >= wp.MaxSchemaProperties {
			break
		}
		node := tpl.Graph[b.NodeID]
		prop := buildComfyOptionProperty(b, node, objectInfo, idx+1, req.Secrets)
		if prop.Validate() != nil {
			prop.Default = nil
			prop.Minimum = nil
			prop.Maximum = nil
			if prop.Type == "enum" && len(prop.Enum) == 0 {
				prop.Type = "string"
			}
		}
		if prop.Validate() != nil {
			continue
		}
		schema.Properties[b.Name] = prop
		if b.Required {
			schema.Required = append(schema.Required, b.Name)
		}
	}

	return wp.InputSchemaResult{
		WorkflowRef:   tpl.ID,
		Version:       sanitizeLine(tpl.Version, req.Secrets, 128),
		Mode:          wp.InputSchemaJSONSchema,
		Schema:        &schema,
		DispatchModes: []wp.DispatchMode{wp.DispatchAsync, wp.DispatchSync},
	}, nil
}

func buildComfyOptionProperty(b paramBinding, node comfyNode, objectInfo map[string]any, order int, secrets map[string]string) wp.OptionProperty {
	title := sanitizeLine(b.Label, secrets, 128)
	if title == "" {
		title = sanitizeLine(b.Name, secrets, 128)
	}
	prop := wp.OptionProperty{
		Type:        "string",
		Title:       title,
		Description: sanitizeLine(b.Description, secrets, 512),
		Order:       order,
	}

	// 1. Inspect ComfyUI /object_info[node.ClassType].input.(required|optional)[b.InputKey].
	if spec := lookupComfyInputSpec(objectInfo, node.ClassType, b.InputKey); len(spec) > 0 {
		applyComfyObjectInfoSpec(&prop, spec, secrets)
	}

	// 2. Apply explicit template binding overrides.
	switch strings.ToLower(strings.TrimSpace(b.Type)) {
	case "string":
		prop.Type = "string"
		if prop.MaxLength == 0 {
			prop.MaxLength = 32768
		}
	case "enum":
		prop.Type = "string"
	case "integer":
		prop.Type = "integer"
		prop.Enum = nil
		prop.MaxLength = 0
		if prop.UIWidget == "" {
			prop.UIWidget = wp.WidgetNumber
		}
	case "number":
		prop.Type = "number"
		prop.Enum = nil
		prop.MaxLength = 0
		if prop.UIWidget == "" {
			prop.UIWidget = wp.WidgetNumber
		}
	case "boolean":
		prop.Type = "boolean"
		prop.Enum = nil
		prop.MaxLength = 0
		prop.Minimum = nil
		prop.Maximum = nil
		if prop.UIWidget == "" {
			prop.UIWidget = wp.WidgetSwitch
		}
	}

	if len(b.Enum) > 0 && (prop.Type == "string" || prop.Type == "enum") {
		prop.Enum = sanitizeEnumList(b.Enum, secrets)
		prop.Minimum = nil
		prop.Maximum = nil
		prop.UIWidget = wp.WidgetSelect
	}
	if prop.Type == "integer" || prop.Type == "number" {
		if b.Minimum != nil {
			v := clampBound(*b.Minimum, prop.Type == "integer")
			prop.Minimum = &v
		}
		if b.Maximum != nil {
			v := clampBound(*b.Maximum, prop.Type == "integer")
			prop.Maximum = &v
		}
		if prop.Minimum != nil && prop.Maximum != nil && *prop.Minimum > *prop.Maximum {
			prop.Minimum = nil
			prop.Maximum = nil
		}
	}
	if w := wp.UIWidget(strings.TrimSpace(b.Widget)); w != "" && w.Valid() {
		prop.UIWidget = w
	}
	if prop.UIWidget == "" {
		switch prop.Type {
		case "integer", "number":
			prop.UIWidget = wp.WidgetNumber
		case "boolean":
			prop.UIWidget = wp.WidgetSwitch
		default:
			if len(prop.Enum) > 0 {
				prop.UIWidget = wp.WidgetSelect
			} else {
				prop.UIWidget = wp.WidgetInput
			}
		}
	}

	defCandidate := b.Default
	if defCandidate == nil && node.Inputs != nil {
		if nodeVal, exists := node.Inputs[b.InputKey]; exists {
			if _, isLink := isNodeLinkValue(nodeVal); !isLink {
				defCandidate = nodeVal
			}
		}
	}
	if defCandidate != nil {
		if coerced := coerceDefault(defCandidate, prop); coerced != nil {
			prop.Default = coerced
		}
	}
	if prop.Type == "string" && prop.MaxLength == 0 {
		prop.MaxLength = 32768
	}
	return prop
}

func lookupComfyInputSpec(objectInfo map[string]any, classType, inputKey string) []any {
	if objectInfo == nil || classType == "" || inputKey == "" {
		return nil
	}
	nodeDef, ok := objectInfo[classType].(map[string]any)
	if !ok || nodeDef == nil {
		return nil
	}
	inputDef, ok := nodeDef["input"].(map[string]any)
	if !ok || inputDef == nil {
		return nil
	}
	for _, section := range []string{"required", "optional"} {
		secMap, ok := inputDef[section].(map[string]any)
		if !ok || secMap == nil {
			continue
		}
		if spec, ok := secMap[inputKey].([]any); ok && len(spec) > 0 {
			return spec
		}
	}
	return nil
}

func applyComfyObjectInfoSpec(prop *wp.OptionProperty, spec []any, secrets map[string]string) {
	var opts map[string]any
	if len(spec) >= 2 {
		opts, _ = spec[1].(map[string]any)
	}

	// Classic ComfyUI combo list: [["euler", "dpmpp_2m", ...], {...}]
	if choices, ok := spec[0].([]any); ok {
		prop.Type = "string"
		prop.Enum = sanitizeAnyStringEnum(choices, secrets)
		prop.UIWidget = wp.WidgetSelect
		if opts != nil && prop.Default == nil {
			if def, ok := opts["default"].(string); ok {
				prop.Default = sanitizeLine(def, secrets, 256)
			}
		}
		return
	}

	typeName, _ := spec[0].(string)
	switch strings.ToUpper(strings.TrimSpace(typeName)) {
	case "COMBO":
		prop.Type = "string"
		prop.UIWidget = wp.WidgetSelect
		if opts != nil {
			if arr, ok := opts["options"].([]any); ok {
				prop.Enum = sanitizeAnyStringEnum(arr, secrets)
			}
			if def, ok := opts["default"].(string); ok {
				prop.Default = sanitizeLine(def, secrets, 256)
			}
		}
	case "STRING":
		prop.Type = "string"
		prop.MaxLength = 32768
		if opts != nil {
			if multi, ok := opts["multiline"].(bool); ok && multi {
				prop.UIWidget = wp.WidgetTextarea
			}
			if def, ok := opts["default"].(string); ok {
				prop.Default = def
			}
		}
	case "INT":
		prop.Type = "integer"
		prop.UIWidget = wp.WidgetNumber
		if opts != nil {
			if mn, ok := extractFloat(opts["min"]); ok {
				v := clampBound(mn, true)
				prop.Minimum = &v
			}
			if mx, ok := extractFloat(opts["max"]); ok {
				v := clampBound(mx, true)
				prop.Maximum = &v
			}
			if def, ok := extractFloat(opts["default"]); ok {
				prop.Default = int64(clampBound(def, true))
			}
		}
	case "FLOAT":
		prop.Type = "number"
		prop.UIWidget = wp.WidgetNumber
		if opts != nil {
			if mn, ok := extractFloat(opts["min"]); ok {
				v := clampBound(mn, false)
				prop.Minimum = &v
			}
			if mx, ok := extractFloat(opts["max"]); ok {
				v := clampBound(mx, false)
				prop.Maximum = &v
			}
			if def, ok := extractFloat(opts["default"]); ok {
				prop.Default = def
			}
		}
	case "BOOLEAN":
		prop.Type = "boolean"
		prop.UIWidget = wp.WidgetSwitch
		if opts != nil {
			if b, ok := opts["default"].(bool); ok {
				prop.Default = b
			}
		}
	}
}

func extractFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	default:
		return 0, false
	}
}

func clampBound(v float64, integer bool) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if integer {
		if v > float64(maxSafeJSONInt) {
			v = float64(maxSafeJSONInt)
		}
		if v < -float64(maxSafeJSONInt) {
			v = -float64(maxSafeJSONInt)
		}
		return math.Trunc(v)
	}
	return v
}

func coerceDefault(v any, prop wp.OptionProperty) any {
	switch prop.Type {
	case "string", "enum":
		s, ok := v.(string)
		if !ok {
			return nil
		}
		if len(prop.Enum) > 0 {
			for _, opt := range prop.Enum {
				if opt == s {
					return s
				}
			}
			return nil
		}
		return s
	case "boolean":
		if b, ok := v.(bool); ok {
			return b
		}
	case "integer":
		if f, ok := extractFloat(v); ok && math.Trunc(f) == f {
			iv := int64(clampBound(f, true))
			if prop.Minimum != nil && float64(iv) < *prop.Minimum {
				return nil
			}
			if prop.Maximum != nil && float64(iv) > *prop.Maximum {
				return nil
			}
			return iv
		}
	case "number":
		if f, ok := extractFloat(v); ok {
			if prop.Minimum != nil && f < *prop.Minimum {
				return nil
			}
			if prop.Maximum != nil && f > *prop.Maximum {
				return nil
			}
			return f
		}
	}
	return nil
}

func sanitizeAnyStringEnum(raw []any, secrets map[string]string) []string {
	strs := make([]string, 0, len(raw))
	for _, elem := range raw {
		if s, ok := elem.(string); ok {
			strs = append(strs, s)
		}
	}
	return sanitizeEnumList(strs, secrets)
}

func sanitizeEnumList(raw []string, secrets map[string]string) []string {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, min(len(raw), 128))
	for _, s := range raw {
		if len(out) >= 128 {
			break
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

func sanitizeTags(tags []string, secrets map[string]string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tags))
	out := make([]string, 0, min(len(tags), wp.MaxTags))
	for _, tag := range tags {
		if len(out) >= wp.MaxTags {
			break
		}
		clean := sanitizeLine(tag, secrets, 64)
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

func asSlice(v any) []any {
	if arr, ok := v.([]any); ok {
		return arr
	}
	return nil
}
