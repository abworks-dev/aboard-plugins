package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/egress"
)

func (p *n8nProvider) TestConnection(ctx context.Context, req wp.TestConnectionRequest) (wp.TestConnectionResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL, false)
	if err != nil {
		return wp.TestConnectionResult{}, err
	}
	started := p.nowUTC()
	status, _, raw, reqErr := c.doRequest(ctx, http.MethodGet, "/api/v1/workflows", "limit=1", nil, true, nil, maxAPIResponseBytes)
	latency := max(p.nowUTC().Sub(started).Milliseconds(), 0)
	if reqErr != nil {
		if errors.Is(reqErr, egress.ErrSSRFBlocked) {
			return wp.TestConnectionResult{}, wp.NewProviderError(wp.CodeSSRFBlocked, "target n8n endpoint is blocked by SSRF boundary")
		}
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latency,
			ErrorCode:    wp.CodeUnavailable,
			ErrorSummary: "无法连接到 n8n 服务，请检查网络或服务地址。",
			Retryable:    true,
		}, nil
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latency,
			ErrorCode:    wp.CodeAuthFailed,
			ErrorSummary: c.redactText(fmt.Sprintf("n8n 拒绝 API Key 认证（HTTP %d）", status)),
		}, nil
	}
	if status != http.StatusOK {
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latency,
			ErrorCode:    wp.CodeUnavailable,
			ErrorSummary: c.redactText(fmt.Sprintf("n8n 接口返回异常状态（HTTP %d）：%s", status, extractErrorSnippet(raw))),
			Retryable:    status >= 500 || status == http.StatusTooManyRequests,
		}, nil
	}
	var page struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := validateCanonicalJSON(raw, maxAPIResponseBytes); err != nil || json.Unmarshal(raw, &page) != nil || page.Data == nil {
		return wp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latency,
			ErrorCode:    wp.CodeUnavailable,
			ErrorSummary: "n8n 连通性探测返回了非预期响应结构。",
		}, nil
	}
	return wp.TestConnectionResult{
		OK:           true,
		Summary:      "已成功连接到 n8n 工作流服务。",
		AccountLabel: sanitizeSingleLine(c.egress.BaseURL().Host, 160),
		LatencyMS:    latency,
	}, nil
}

// ListWorkflows projects only safe metadata (never raw node parameters or credentials).
func (p *n8nProvider) ListWorkflows(ctx context.Context, req wp.ListWorkflowsRequest) (wp.ListWorkflowsResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL, false)
	if err != nil {
		return wp.ListWorkflowsResult{}, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}

	query := url.Values{"limit": {strconv.Itoa(limit)}}
	if req.Cursor != "" {
		query.Set("cursor", req.Cursor)
	}
	for k, v := range req.Filters {
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		switch k {
		case "active":
			switch strings.ToLower(val) {
			case "true", "false":
				query.Set("active", strings.ToLower(val))
			default:
				return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeInvalidInput, "active filter must be true or false")
			}
		case "name":
			query.Set("name", sanitizeSingleLine(val, 256))
		default:
			return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeInvalidInput, "unsupported n8n list_workflows filter")
		}
	}

	code, _, data, reqErr := c.doRequest(ctx, http.MethodGet, "/api/v1/workflows", query.Encode(), nil, true, nil, maxAPIResponseBytes)
	if reqErr != nil {
		if errors.Is(reqErr, egress.ErrSSRFBlocked) {
			return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeSSRFBlocked, "target n8n endpoint is blocked by SSRF boundary")
		}
		return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeUnavailable, "n8n workflow list request failed")
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeAuthFailed, fmt.Sprintf("n8n rejected workflow list request (HTTP %d)", code))
	}
	var page struct {
		Data       []json.RawMessage `json:"data"`
		NextCursor string            `json:"nextCursor"`
	}
	if code != http.StatusOK || validateCanonicalJSON(data, maxAPIResponseBytes) != nil ||
		json.Unmarshal(data, &page) != nil || page.Data == nil || len(page.Data) > limit {
		return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeUnavailable, fmt.Sprintf("n8n workflow list returned invalid response (HTTP %d)", code))
	}
	if page.NextCursor != "" && (len(page.NextCursor) > wp.MaxCursorBytes || page.NextCursor == req.Cursor) {
		return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeUnavailable, "n8n workflow list returned invalid or cyclic cursor")
	}

	items := make([]wp.WorkflowSummary, 0, len(page.Data))
	seen := make(map[string]struct{}, len(page.Data))
	for _, row := range page.Data {
		var rawItem struct {
			ID              string `json:"id"`
			Name            string `json:"name"`
			Active          bool   `json:"active"`
			VersionID       string `json:"versionId"`
			ActiveVersionID string `json:"activeVersionId"`
			UpdatedAt       string `json:"updatedAt"`
			ActiveVersion   *struct {
				VersionID string `json:"versionId"`
			} `json:"activeVersion"`
		}
		if json.Unmarshal(row, &rawItem) != nil || !validRemoteID(rawItem.ID) {
			return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeUnavailable, "n8n workflow list contained invalid workflow entry")
		}
		if _, dup := seen[rawItem.ID]; dup {
			return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeUnavailable, "n8n workflow list contained duplicate workflow id")
		}
		seen[rawItem.ID] = struct{}{}

		name := sanitizeSingleLine(rawItem.Name, 256)
		if name == "" {
			name = rawItem.ID
		}
		ver := rawItem.VersionID
		if rawItem.ActiveVersionID != "" {
			ver = rawItem.ActiveVersionID
		} else if rawItem.ActiveVersion != nil && rawItem.ActiveVersion.VersionID != "" {
			ver = rawItem.ActiveVersion.VersionID
		}
		if ver != "" && !validRemoteID(ver) {
			return wp.ListWorkflowsResult{}, wp.NewProviderError(wp.CodeUnavailable, "n8n workflow list contained invalid versionId")
		}
		active := rawItem.Active
		items = append(items, wp.WorkflowSummary{
			WorkflowRef: rawItem.ID,
			Name:        name,
			Version:     ver,
			Active:      &active,
			UpdatedAt:   normalizeRFC3339(rawItem.UpdatedAt),
		})
	}
	return wp.ListWorkflowsResult{
		Workflows:  items,
		NextCursor: sanitizeSingleLine(page.NextCursor, wp.MaxCursorBytes),
	}, nil
}

// ListRuns projects execution metadata with canonical 7-state statuses and RFC3339 timestamps.
func (p *n8nProvider) ListRuns(ctx context.Context, req wp.ListRunsRequest) (wp.ListRunsResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL, false)
	if err != nil {
		return wp.ListRunsResult{}, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}

	query := url.Values{
		"limit":       {strconv.Itoa(limit)},
		"includeData": {"false"},
	}
	if req.Cursor != "" {
		query.Set("cursor", req.Cursor)
	}

	workflowFilter := req.WorkflowRef
	statusFilter := req.Status
	for k, v := range req.Filters {
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		switch k {
		case "workflowRef":
			if workflowFilter == "" {
				workflowFilter = val
			}
		case "status":
			if statusFilter == "" {
				st := wp.RunStatus(val)
				if !st.Valid() {
					return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeInvalidInput, "invalid canonical run status filter")
				}
				statusFilter = st
			}
		default:
			return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeInvalidInput, "unsupported n8n list_runs filter")
		}
	}

	if workflowFilter != "" {
		if !validRemoteID(workflowFilter) {
			return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeInvalidInput, "invalid workflowRef filter")
		}
		query.Set("workflowId", workflowFilter)
	}
	if statusFilter != "" {
		n8nStatus, ok := canonicalToN8nStatus(statusFilter)
		if !ok {
			return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeInvalidInput, "invalid status filter")
		}
		query.Set("status", n8nStatus)
	}

	code, _, data, reqErr := c.doRequest(ctx, http.MethodGet, "/api/v1/executions", query.Encode(), nil, true, nil, maxAPIResponseBytes)
	if reqErr != nil {
		if errors.Is(reqErr, egress.ErrSSRFBlocked) {
			return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeSSRFBlocked, "target n8n endpoint is blocked by SSRF boundary")
		}
		return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeUnavailable, "n8n execution list request failed")
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeAuthFailed, fmt.Sprintf("n8n rejected execution list request (HTTP %d)", code))
	}
	var page struct {
		Data       []json.RawMessage `json:"data"`
		NextCursor string            `json:"nextCursor"`
	}
	if code != http.StatusOK || validateCanonicalJSON(data, maxAPIResponseBytes) != nil ||
		json.Unmarshal(data, &page) != nil || page.Data == nil || len(page.Data) > limit {
		return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeUnavailable, fmt.Sprintf("n8n execution list returned invalid response (HTTP %d)", code))
	}
	if page.NextCursor != "" && (len(page.NextCursor) > wp.MaxCursorBytes || page.NextCursor == req.Cursor) {
		return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeUnavailable, "n8n execution list returned invalid or cyclic cursor")
	}

	runs := make([]wp.RunSummary, 0, len(page.Data))
	seen := make(map[string]struct{}, len(page.Data))
	for _, row := range page.Data {
		var rawItem struct {
			ID         string `json:"id"`
			WorkflowID string `json:"workflowId"`
			Status     string `json:"status"`
			StartedAt  string `json:"startedAt"`
			StoppedAt  string `json:"stoppedAt"`
		}
		if json.Unmarshal(row, &rawItem) != nil || !validRemoteID(rawItem.ID) || !validRemoteID(rawItem.WorkflowID) || rawItem.Status == "" {
			return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeUnavailable, "n8n execution list contained invalid execution entry")
		}
		if workflowFilter != "" && rawItem.WorkflowID != workflowFilter {
			return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeUnavailable, "n8n execution list returned entry for unexpected workflow")
		}
		if _, dup := seen[rawItem.ID]; dup {
			return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeUnavailable, "n8n execution list contained duplicate execution id")
		}
		seen[rawItem.ID] = struct{}{}

		startedAt := normalizeRFC3339(rawItem.StartedAt)
		finishedAt := normalizeRFC3339(rawItem.StoppedAt)
		runs = append(runs, wp.RunSummary{
			ExternalRunID: rawItem.ID,
			WorkflowRef:   rawItem.WorkflowID,
			Status:        n8nToCanonicalStatus(rawItem.Status),
			StartedAt:     startedAt,
			FinishedAt:    finishedAt,
			DurationMS:    computeDurationMS(startedAt, finishedAt),
		})
	}
	return wp.ListRunsResult{
		Runs:       runs,
		NextCursor: sanitizeSingleLine(page.NextCursor, wp.MaxCursorBytes),
	}, nil
}

func canonicalToN8nStatus(st wp.RunStatus) (string, bool) {
	switch st {
	case wp.StatusQueued:
		return "new", true
	case wp.StatusRunning:
		return "running", true
	case wp.StatusWaitingInput:
		return "waiting", true
	case wp.StatusSucceeded:
		return "success", true
	case wp.StatusFailed:
		return "error", true
	case wp.StatusCanceled:
		return "canceled", true
	case wp.StatusUnknown:
		return "unknown", true
	default:
		return "", false
	}
}

func n8nToCanonicalStatus(raw string) wp.RunStatus {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "new":
		return wp.StatusQueued
	case "running":
		return wp.StatusRunning
	case "waiting":
		return wp.StatusWaitingInput
	case "success":
		return wp.StatusSucceeded
	case "canceled", "cancelled":
		return wp.StatusCanceled
	case "error", "crashed":
		return wp.StatusFailed
	default:
		return wp.StatusUnknown
	}
}
