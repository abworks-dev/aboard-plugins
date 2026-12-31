package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
)

var schemaKeyRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)

func (p *difyProvider) TestConnection(ctx context.Context, req wp.TestConnectionRequest) (wp.TestConnectionResult, error) {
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
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latency,
			ErrorCode:    outcome.errCode,
			ErrorSummary: outcome.summary,
			Retryable:    outcome.ambiguous && !outcome.rejected,
		}, nil
	}
	name := sanitizeSingleLine(str(doc["name"]), 160)
	mode := sanitizeSingleLine(str(doc["mode"]), 64)
	if name == "" || mode == "" {
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latency,
			ErrorCode:    wp.CodeUnavailable,
			ErrorSummary: "Dify 应用信息缺少名称或模式字段",
		}, nil
	}
	if mode != "workflow" {
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latency,
			ErrorCode:    wp.CodeInvalidInput,
			ErrorSummary: sanitizeSingleLine(fmt.Sprintf("目标 Dify 应用不是工作流类型（当前模式：%s）", mode), wp.MaxErrorMsgBytes),
		}, nil
	}
	return wp.TestConnectionResult{
		OK:           true,
		Summary:      sanitizeSingleLine(fmt.Sprintf("已连接到 Dify 工作流应用「%s」", name), wp.MaxSummaryBytes),
		AccountLabel: name,
		LatencyMS:    latency,
	}, nil
}

func (p *difyProvider) GetWorkflow(ctx context.Context, req wp.GetWorkflowRequest) (wp.WorkflowDetail, error) {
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
	mode := sanitizeSingleLine(str(doc["mode"]), 64)
	if name == "" || mode == "" {
		return wp.WorkflowDetail{}, wp.NewProviderError(wp.CodeUnavailable, "missing Dify application name or mode")
	}
	if mode != "workflow" {
		return wp.WorkflowDetail{}, wp.NewProviderError(wp.CodeInvalidInput, "target Dify application is not a workflow")
	}

	tags := extractCleanTags(doc["tags"])
	meta := map[string]string{"mode": mode}
	if author := sanitizeSingleLine(str(doc["author_name"]), 256); author != "" {
		meta["authorName"] = author
	}

	active := true
	version := sanitizeSingleLine(str(doc["workflow_id"]), 128)
	versionMatched := true
	if req.ExpectedVersion != "" {
		versionMatched = version != "" && version == req.ExpectedVersion
	}

	return wp.WorkflowDetail{
		WorkflowRef:    req.WorkflowRef,
		Name:           name,
		Description:    sanitizeSingleLine(str(doc["description"]), wp.MaxDescriptionBytes),
		Version:        version,
		VersionMatched: versionMatched,
		Active:         &active,
		Tags:           tags,
		Metadata:       meta,
	}, nil
}

func (p *difyProvider) GetInputSchema(ctx context.Context, req wp.GetInputSchemaRequest) (wp.InputSchemaResult, error) {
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
		return wp.InputSchemaResult{}, wp.NewProviderError(wp.CodeUnavailable, "Dify /parameters response is missing user_input_form array")
	}
	schema, err := translateDifyInputForm(rawForm)
	if err != nil {
		return wp.InputSchemaResult{}, err
	}
	return wp.InputSchemaResult{
		WorkflowRef:   req.WorkflowRef,
		Version:       req.VersionPin,
		Mode:          wp.InputSchemaJSONSchema,
		Schema:        &schema,
		DispatchModes: []wp.DispatchMode{wp.DispatchSync, wp.DispatchStream},
	}, nil
}

// translateDifyInputForm converts Dify's proprietary user_input_form array
// (text-input, paragraph, number, select, checkbox) into a standard closed
// OptionsSchema with UIWidget hints so Workbench needs zero Dify-specific code.
func translateDifyInputForm(form []any) (wp.OptionsSchema, error) {
	schema := wp.EmptyOptionsSchema()
	seenLower := make(map[string]struct{}, len(form))

	order := 0
	for _, entry := range form {
		item := obj(entry)
		if len(item) != 1 {
			return wp.OptionsSchema{}, wp.NewProviderError(wp.CodeUnavailable, "malformed Dify user_input_form entry")
		}
		var fieldKind string
		var fieldCfg object
		for k, v := range item {
			fieldKind = strings.ToLower(strings.TrimSpace(k))
			fieldCfg = obj(v)
		}
		if fieldCfg == nil {
			return wp.OptionsSchema{}, wp.NewProviderError(wp.CodeUnavailable, "malformed Dify user_input_form field definition")
		}
		variable := strings.TrimSpace(str(fieldCfg["variable"]))
		if !schemaKeyRe.MatchString(variable) {
			return wp.OptionsSchema{}, wp.NewProviderError(wp.CodeUnavailable, "invalid Dify input variable name")
		}
		lowerVar := strings.ToLower(variable)
		if _, dup := seenLower[lowerVar]; dup {
			return wp.OptionsSchema{}, wp.NewProviderError(wp.CodeUnavailable, "duplicate Dify input variable name")
		}
		if len(schema.Properties) >= wp.MaxSchemaProperties {
			return wp.OptionsSchema{}, wp.NewProviderError(wp.CodeQuotaExceeded, "Dify input form exceeds maximum supported field count")
		}
		seenLower[lowerVar] = struct{}{}
		order++

		title := sanitizeSingleLine(str(fieldCfg["label"]), 128)
		if title == "" {
			title = variable
		}
		prop := wp.OptionProperty{
			Title: title,
			Order: order,
		}

		maxLen := int(nonNegInt64(fieldCfg["max_length"]))
		if maxLen > wp.MaxConfigBytes {
			maxLen = wp.MaxConfigBytes
		}

		switch fieldKind {
		case "text-input", "text_input":
			prop.Type = "string"
			prop.UIWidget = wp.WidgetInput
			if maxLen > 0 {
				prop.MaxLength = maxLen
			}
			if defStr, ok := fieldCfg["default"].(string); ok && defStr != "" {
				if prop.MaxLength == 0 || len([]rune(defStr)) <= prop.MaxLength {
					prop.Default = defStr
				}
			}
		case "paragraph":
			prop.Type = "string"
			prop.UIWidget = wp.WidgetTextarea
			if maxLen > 0 {
				prop.MaxLength = maxLen
			}
			if defStr, ok := fieldCfg["default"].(string); ok && defStr != "" {
				if prop.MaxLength == 0 || len([]rune(defStr)) <= prop.MaxLength {
					prop.Default = defStr
				}
			}
		case "number":
			prop.Type = "number"
			prop.UIWidget = wp.WidgetNumber
			if f, ok := parseOptionalNumber(fieldCfg["default"]); ok {
				prop.Default = f
			}
		case "select":
			opts := extractSelectOptions(fieldCfg["options"])
			prop.Type = "string"
			if len(opts) > 0 {
				prop.Enum = opts
				prop.UIWidget = wp.WidgetSelect
				if defStr, ok := fieldCfg["default"].(string); ok {
					defClean := sanitizeSingleLine(defStr, 256)
					for _, opt := range opts {
						if opt == defClean {
							prop.Default = defClean
							break
						}
					}
				}
			} else {
				prop.UIWidget = wp.WidgetInput
			}
		case "checkbox":
			prop.Type = "boolean"
			prop.UIWidget = wp.WidgetSwitch
			if b, ok := fieldCfg["default"].(bool); ok {
				prop.Default = b
			}
		case "json_object", "json-object":
			prop.Type = "string"
			prop.UIWidget = wp.WidgetJSON
		default:
			// Graceful fallback for newer Dify field controls while preserving closed schema invariants.
			prop.Type = "string"
			prop.UIWidget = wp.WidgetInput
			prop.Description = sanitizeSingleLine(fmt.Sprintf("Dify 输入类型：%s", fieldKind), 256)
		}

		if err := prop.Validate(); err != nil {
			return wp.OptionsSchema{}, wp.NewProviderError(wp.CodeUnavailable, "cannot translate Dify input field into valid schema property")
		}
		schema.Properties[variable] = prop
		if reqBool, _ := fieldCfg["required"].(bool); reqBool {
			schema.Required = append(schema.Required, variable)
		}
	}

	if err := schema.Validate(); err != nil {
		return wp.OptionsSchema{}, wp.NewProviderError(wp.CodeUnavailable, "translated Dify input schema failed validation")
	}
	return schema, nil
}

func extractSelectOptions(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, min(len(raw), 128))
	seen := make(map[string]struct{}, len(raw))
	for _, elem := range raw {
		if len(out) >= 128 {
			break
		}
		opt := sanitizeSingleLine(str(elem), 256)
		if opt == "" {
			continue
		}
		if _, dup := seen[opt]; dup {
			continue
		}
		seen[opt] = struct{}{}
		out = append(out, opt)
	}
	return out
}

func parseOptionalNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case jsonNumber:
		f, err := x.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func extractCleanTags(v any) []string {
	raw, ok := v.([]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	tags := make([]string, 0, min(len(raw), wp.MaxTags))
	seen := make(map[string]struct{}, len(raw))
	for _, elem := range raw {
		if len(tags) >= wp.MaxTags {
			break
		}
		t := sanitizeSingleLine(str(elem), 64)
		if t == "" {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		tags = append(tags, t)
	}
	if len(tags) == 0 {
		return nil
	}
	return tags
}

type pageCursor struct {
	Page int `json:"page"`
}

func encodePageCursor(page int) string {
	raw, _ := json.Marshal(pageCursor{Page: page})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodePageCursor(raw string) (int, error) {
	if raw == "" {
		return 1, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, wp.NewProviderError(wp.CodeInvalidInput, "invalid pagination cursor")
	}
	var c pageCursor
	if err := wp.DecodeStrictWithLimit(decoded, &c, 256); err != nil || c.Page < 1 || c.Page > 99999 {
		return 0, wp.NewProviderError(wp.CodeInvalidInput, "invalid pagination cursor page")
	}
	return c.Page, nil
}

func (p *difyProvider) ListRuns(ctx context.Context, req wp.ListRunsRequest) (wp.ListRunsResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.ListRunsResult{}, err
	}
	page, err := decodePageCursor(req.Cursor)
	if err != nil {
		return wp.ListRunsResult{}, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultPageLimit
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}

	q := url.Values{
		"page":  {strconv.Itoa(page)},
		"limit": {strconv.Itoa(limit)},
	}
	filterClientSideStatus := wp.RunStatus("")
	switch req.Status {
	case "":
	case wp.StatusSucceeded:
		q.Set("status", "succeeded")
	case wp.StatusFailed:
		q.Set("status", "failed")
	case wp.StatusCanceled:
		q.Set("status", "stopped")
	default:
		// Dify /workflows/logs query param only supports succeeded|failed|stopped;
		// filter other canonical statuses cleanly after fetching.
		filterClientSideStatus = req.Status
	}

	for k, v := range req.Filters {
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		switch k {
		case "keyword":
			q.Set("keyword", sanitizeSingleLine(val, 256))
		case "user":
			q.Set("created_by_end_user_session_id", sanitizeSingleLine(val, 256))
		default:
			return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeInvalidInput, "unsupported Dify list_runs filter")
		}
	}

	doc, outcome, err := c.fetch(ctx, "/workflows/logs", q, nil)
	if err != nil {
		return wp.ListRunsResult{}, err
	}
	if doc == nil {
		return wp.ListRunsResult{}, wp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rows, ok := doc["data"].([]any)
	if !ok || len(rows) > limit {
		return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeUnavailable, "invalid Dify workflow log page")
	}

	runs := make([]wp.RunSummary, 0, len(rows))
	for _, item := range rows {
		r := obj(obj(item)["workflow_run"])
		id := str(r["id"])
		rawStatus := str(r["status"])
		if !safeID.MatchString(id) || rawStatus == "" {
			return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeUnavailable, "Dify log entry is missing run id or status")
		}
		canonicalStatus := mapDifyRunStatus(rawStatus)
		if filterClientSideStatus != "" && canonicalStatus != filterClientSideStatus {
			continue
		}
		createdAt := nonNegInt64(r["created_at"])
		finishedAt := nonNegInt64(r["finished_at"])
		durationMS := elapsedSecondsToMS(r["elapsed_time"])
		if durationMS == 0 && createdAt > 0 && finishedAt >= createdAt {
			durationMS = (finishedAt - createdAt) * 1000
		}
		summary := wp.RunSummary{
			ExternalRunID: id,
			WorkflowRef:   req.WorkflowRef,
			Version:       sanitizeSingleLine(str(r["version"]), 128),
			Status:        canonicalStatus,
			StartedAt:     unixSecondsToRFC3339(createdAt),
			FinishedAt:    unixSecondsToRFC3339(finishedAt),
			DurationMS:    durationMS,
		}
		if canonicalStatus == wp.StatusFailed {
			if errMsg := c.redact(str(r["error"])); errMsg != "" {
				summary.ErrorSummary = errMsg
			}
		}
		runs = append(runs, summary)
	}

	var nextCursor string
	if hasMore, _ := doc["has_more"].(bool); hasMore {
		nextCursor = encodePageCursor(page + 1)
	}
	return wp.ListRunsResult{
		Runs:       runs,
		NextCursor: nextCursor,
	}, nil
}
