package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/egress"
)

func (p *comfyProvider) unknownReceipt(
	operationID, idempotencyKey, workflowRef, externalRunID string,
	httpStatus int,
	outcome, summary string,
	secrets map[string]string,
) wp.RunReceipt {
	cleanSummary := sanitizeLine(summary, secrets, wp.MaxErrorMsgBytes)
	if cleanSummary == "" {
		cleanSummary = "ComfyUI 任务状态无法确认，已保留记录请勿盲目重复提交。"
	}
	return wp.RunReceipt{
		Status:        wp.StatusUnknown,
		ExternalRunID: sanitizeLine(externalRunID, secrets, 256),
		WorkflowRef:   workflowRef,
		ErrorCode:     wp.CodeUnavailable,
		ErrorSummary:  cleanSummary,
		Retryable:     false,
		Investigation: &wp.InvestigationReceipt{
			OperationID:    operationID,
			IdempotencyKey: idempotencyKey,
			ExternalRunID:  sanitizeLine(externalRunID, secrets, 256),
			HTTPStatus:     httpStatus,
			Outcome:        outcome,
			Summary:        cleanSummary,
			CheckedAt:      p.now().Format("2006-01-02T15:04:05Z"),
		},
	}
}

func cloneAndInjectGraph(tpl workflowTemplate, rawInputs json.RawMessage) (map[string]any, error) {
	var userInputs map[string]any
	if err := wp.DecodeStrictWithLimit(rawInputs, &userInputs, wp.MaxInputsBytes); err != nil || userInputs == nil {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "运行参数必须为合法 JSON 对象。")
	}

	bindingByName := make(map[string]paramBinding, len(tpl.Bindings))
	for _, b := range tpl.Bindings {
		bindingByName[b.Name] = b
	}
	for k := range userInputs {
		if _, ok := bindingByName[k]; !ok {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "存在未在 ComfyUI 模板中声明的输入参数："+sanitizeLine(k, nil, 64))
		}
	}

	rawGraph, err := json.Marshal(tpl.Graph)
	if err != nil {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "无法克隆模板节点图。")
	}
	cloned, err := decodeMap(rawGraph)
	if err != nil {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "无法解析模板节点图。")
	}

	for _, b := range tpl.Bindings {
		val, provided := userInputs[b.Name]
		if !provided || val == nil {
			if b.Required {
				return nil, wp.NewProviderError(wp.CodeInvalidInput, "缺少必填参数："+b.Name)
			}
			continue
		}
		validated, valErr := validateBindingInput(b, val)
		if valErr != nil {
			return nil, valErr
		}
		nodeMap, ok := cloned[b.NodeID].(map[string]any)
		if !ok {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "模板参数目标节点不存在。")
		}
		inputsMap, ok := nodeMap["inputs"].(map[string]any)
		if !ok || inputsMap == nil {
			inputsMap = map[string]any{}
			nodeMap["inputs"] = inputsMap
		}
		inputsMap[b.InputKey] = validated
	}
	return cloned, nil
}

func validateBindingInput(b paramBinding, val any) (any, error) {
	switch strings.ToLower(strings.TrimSpace(b.Type)) {
	case "integer":
		f, ok := extractFloat(val)
		if !ok || math.Trunc(f) != f || f < -float64(maxSafeJSONInt) || f > float64(maxSafeJSONInt) {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "参数 "+b.Name+" 必须为有效整数。")
		}
		if b.Minimum != nil && f < *b.Minimum {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "参数 "+b.Name+" 小于允许下限。")
		}
		if b.Maximum != nil && f > *b.Maximum {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "参数 "+b.Name+" 超过允许上限。")
		}
		return int64(f), nil
	case "number":
		f, ok := extractFloat(val)
		if !ok {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "参数 "+b.Name+" 必须为有效数值。")
		}
		if b.Minimum != nil && f < *b.Minimum {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "参数 "+b.Name+" 小于允许下限。")
		}
		if b.Maximum != nil && f > *b.Maximum {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "参数 "+b.Name+" 超过允许上限。")
		}
		return f, nil
	case "boolean":
		bv, ok := val.(bool)
		if !ok {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "参数 "+b.Name+" 必须为布尔值。")
		}
		return bv, nil
	default:
		s, ok := val.(string)
		if !ok {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "参数 "+b.Name+" 必须为字符串。")
		}
		if len(s) > 32768 {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "参数 "+b.Name+" 超过长度上限。")
		}
		if len(b.Enum) > 0 && !slices.Contains(b.Enum, s) {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "参数 "+b.Name+" 不在模板允许的选项范围内。")
		}
		return s, nil
	}
}

func (p *comfyProvider) StartRun(ctx context.Context, req wp.StartRunRequest) (wp.RunReceipt, error) {
	client, parsed, token, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.RunReceipt{}, err
	}
	tpl, ok := findTemplate(parsed.templates, req.WorkflowRef)
	if !ok {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeNotFound, "未找到指定的 ComfyUI 模板。")
	}
	if req.VersionPin != "" && tpl.Version != "" && req.VersionPin != tpl.Version {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeVersionDrift, "ComfyUI 模板版本与预期版本不一致。")
	}

	graph, err := cloneAndInjectGraph(tpl, req.Inputs)
	if err != nil {
		return wp.RunReceipt{}, err
	}

	payload := map[string]any{
		"prompt":    graph,
		"client_id": "aboard-workflow-provider",
		"extra_data": map[string]any{
			"aboard_template_id":     tpl.ID,
			"aboard_idempotency_key": req.IdempotencyKey,
		},
	}

	started := p.now()
	status, raw, callErr := p.doJSON(ctx, client, token, http.MethodPost, "/prompt", nil, payload)
	if callErr != nil {
		if errors.Is(callErr, egress.ErrSSRFBlocked) {
			return wp.RunReceipt{}, wp.NewProviderError(wp.CodeSSRFBlocked, "目标地址被安全策略拦截。")
		}
		return p.unknownReceipt(req.OperationID, req.IdempotencyKey, tpl.ID, "", status,
			"prompt_transport_error", "向 ComfyUI 提交队列后发生网络异常，任务是否入队未确认，请先查看队列与历史。", req.Secrets), nil
	}

	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return wp.RunReceipt{
			Status:       wp.StatusFailed,
			WorkflowRef:  tpl.ID,
			Version:      sanitizeLine(tpl.Version, req.Secrets, 128),
			ErrorCode:    wp.CodeAuthFailed,
			ErrorSummary: fmt.Sprintf("ComfyUI 鉴权未通过（HTTP %d）。", status),
			Retryable:    false,
		}, nil
	}
	if status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests {
		errMsg := extractComfyPromptError(raw, req.Secrets)
		if errMsg == "" {
			errMsg = fmt.Sprintf("ComfyUI 拒绝了节点图提交（HTTP %d）。", status)
		}
		return wp.RunReceipt{
			Status:       wp.StatusFailed,
			WorkflowRef:  tpl.ID,
			Version:      sanitizeLine(tpl.Version, req.Secrets, 128),
			ErrorCode:    wp.CodeInvalidInput,
			ErrorSummary: errMsg,
			Retryable:    false,
		}, nil
	}
	if status < 200 || status >= 300 {
		return p.unknownReceipt(req.OperationID, req.IdempotencyKey, tpl.ID, "", status,
			"prompt_upstream_error", fmt.Sprintf("ComfyUI 提交接口返回 HTTP %d，结果未确认。", status), req.Secrets), nil
	}

	doc, decErr := decodeMap(raw)
	if decErr != nil {
		return p.unknownReceipt(req.OperationID, req.IdempotencyKey, tpl.ID, "", status,
			"prompt_malformed_response", "ComfyUI 提交响应为畸形 JSON，结果未确认。", req.Secrets), nil
	}
	promptID := strings.TrimSpace(asString(doc["prompt_id"]))
	if !safeIDRe.MatchString(promptID) {
		if nodeErrs, ok := doc["node_errors"].(map[string]any); ok && len(nodeErrs) > 0 {
			return wp.RunReceipt{
				Status:       wp.StatusFailed,
				WorkflowRef:  tpl.ID,
				Version:      sanitizeLine(tpl.Version, req.Secrets, 128),
				ErrorCode:    wp.CodeInvalidInput,
				ErrorSummary: extractComfyPromptError(raw, req.Secrets),
				Retryable:    false,
			}, nil
		}
		return p.unknownReceipt(req.OperationID, req.IdempotencyKey, tpl.ID, "", status,
			"missing_prompt_id", "ComfyUI 响应缺少有效的 prompt_id，已保留为未知状态以防重复入队。", req.Secrets), nil
	}

	if req.Mode == wp.DispatchSync {
		return p.pollUntilBounded(ctx, client, token, promptID, tpl.ID, tpl.Version, started, req.Secrets), nil
	}

	runStatus := wp.StatusQueued
	if qStatus, found := p.lookupPromptQueueStatus(ctx, client, token, promptID); found {
		runStatus = qStatus
	}
	return wp.RunReceipt{
		Status:        runStatus,
		ExternalRunID: promptID,
		WorkflowRef:   tpl.ID,
		Version:       sanitizeLine(tpl.Version, req.Secrets, 128),
		StartedAt:     started.Format("2006-01-02T15:04:05Z"),
	}, nil
}

func (p *comfyProvider) pollUntilBounded(
	ctx context.Context,
	client *egress.Client,
	token, promptID, workflowRef, version string,
	started time.Time,
	secrets map[string]string,
) wp.RunReceipt {
	pollInterval := p.pollInterval
	if pollInterval <= 0 {
		pollInterval = defaultPollInterval
	}
	pollMax := p.syncPollMax
	if pollMax <= 0 {
		pollMax = defaultSyncPollLimit
	}
	deadline := time.Now().Add(pollMax)
	for {
		rec, found, err := p.fetchHistoryRun(ctx, client, token, promptID, workflowRef, secrets)
		if err == nil && found {
			if rec.Version == "" {
				rec.Version = sanitizeLine(version, secrets, 128)
			}
			if rec.Status.IsTerminal() {
				return rec
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	runStatus := wp.StatusRunning
	if qStatus, found := p.lookupPromptQueueStatus(ctx, client, token, promptID); found {
		runStatus = qStatus
	}
	return wp.RunReceipt{
		Status:        runStatus,
		ExternalRunID: promptID,
		WorkflowRef:   workflowRef,
		Version:       sanitizeLine(version, secrets, 128),
		StartedAt:     started.Format("2006-01-02T15:04:05Z"),
	}
}

func extractComfyPromptError(raw []byte, secrets map[string]string) string {
	doc, err := decodeMap(raw)
	if err != nil {
		return ""
	}
	if errObj, ok := doc["error"].(map[string]any); ok && errObj != nil {
		msg := sanitizeLine(asString(errObj["message"]), secrets, 256)
		details := sanitizeLine(asString(errObj["details"]), secrets, 200)
		if msg != "" && details != "" {
			return sanitizeLine(msg+"："+details, secrets, wp.MaxErrorMsgBytes)
		}
		if msg != "" {
			return msg
		}
	}
	if nodeErrs, ok := doc["node_errors"].(map[string]any); ok && len(nodeErrs) > 0 {
		nodeIDs := make([]string, 0, len(nodeErrs))
		for k := range nodeErrs {
			nodeIDs = append(nodeIDs, sanitizeLine(k, secrets, 32))
		}
		sort.Strings(nodeIDs)
		return sanitizeLine("ComfyUI 节点校验失败（节点："+strings.Join(nodeIDs, ", ")+"）。", secrets, wp.MaxErrorMsgBytes)
	}
	return ""
}

func (p *comfyProvider) lookupPromptQueueStatus(ctx context.Context, client *egress.Client, token, promptID string) (wp.RunStatus, bool) {
	status, raw, err := p.doJSON(ctx, client, token, http.MethodGet, "/queue", nil, nil)
	if err != nil || status < 200 || status >= 300 {
		return "", false
	}
	doc, err := decodeMap(raw)
	if err != nil {
		return "", false
	}
	if queueContainsPrompt(doc["queue_running"], promptID) {
		return wp.StatusRunning, true
	}
	if queueContainsPrompt(doc["queue_pending"], promptID) {
		return wp.StatusQueued, true
	}
	return "", false
}

func queueContainsPrompt(rawList any, promptID string) bool {
	for _, entry := range asSlice(rawList) {
		tuple := asSlice(entry)
		if len(tuple) >= 2 && strings.TrimSpace(asString(tuple[1])) == promptID {
			return true
		}
	}
	return false
}

func (p *comfyProvider) fetchHistoryRun(
	ctx context.Context,
	client *egress.Client,
	token, promptID, fallbackWorkflowRef string,
	secrets map[string]string,
) (wp.RunReceipt, bool, error) {
	status, raw, err := p.doJSON(ctx, client, token, http.MethodGet, "/history/"+url.PathEscape(promptID), nil, nil)
	if err != nil {
		return wp.RunReceipt{}, false, err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return wp.RunReceipt{}, false, wp.NewProviderError(wp.CodeAuthFailed, "ComfyUI 鉴权未通过。")
	}
	if status == http.StatusNotFound {
		return wp.RunReceipt{}, false, nil
	}
	if status < 200 || status >= 300 {
		return wp.RunReceipt{}, false, fmt.Errorf("history HTTP %d", status)
	}
	doc, decErr := decodeMap(raw)
	if decErr != nil {
		return wp.RunReceipt{}, false, decErr
	}
	entry, ok := doc[promptID].(map[string]any)
	if !ok || entry == nil {
		return wp.RunReceipt{}, false, nil
	}
	return buildReceiptFromHistory(promptID, entry, fallbackWorkflowRef, client, secrets), true, nil
}

func buildReceiptFromHistory(
	promptID string,
	entry map[string]any,
	fallbackWorkflowRef string,
	client *egress.Client,
	secrets map[string]string,
) wp.RunReceipt {
	wfRef := extractTemplateIDFromPromptTuple(entry["prompt"])
	if wfRef == "" {
		wfRef = fallbackWorkflowRef
	}

	runStatus := wp.StatusRunning
	errSummary := ""
	errCode := ""
	var startedAt, finishedAt string
	var stepEvents []wp.StepEvent

	if statusObj, ok := entry["status"].(map[string]any); ok && statusObj != nil {
		statusStr := strings.ToLower(strings.TrimSpace(asString(statusObj["status_str"])))
		completed, _ := statusObj["completed"].(bool)
		switch statusStr {
		case "success":
			runStatus = wp.StatusSucceeded
		case "error":
			runStatus = wp.StatusFailed
			errCode = wp.CodePluginError
		default:
			if completed {
				runStatus = wp.StatusSucceeded
			}
		}

		for _, rawMsg := range asSlice(statusObj["messages"]) {
			pair := asSlice(rawMsg)
			if len(pair) < 2 {
				continue
			}
			evName := sanitizeLine(asString(pair[0]), secrets, 64)
			evBody, _ := pair[1].(map[string]any)
			ts := ""
			if evBody != nil {
				ts = parseComfyTimestamp(evBody["timestamp"])
			}
			if evName == "execution_start" && ts != "" && startedAt == "" {
				startedAt = ts
			}
			if (evName == "execution_success" || evName == "execution_error" || evName == "execution_interrupted") && ts != "" {
				finishedAt = ts
			}
			summary := ""
			if evName == "execution_interrupted" {
				runStatus = wp.StatusCanceled
				errCode = ""
				errSummary = ""
			}
			if evName == "execution_error" && evBody != nil {
				runStatus = wp.StatusFailed
				errCode = wp.CodePluginError
				nodeType := sanitizeLine(asString(evBody["node_type"]), secrets, 96)
				excMsg := sanitizeLine(asString(evBody["exception_message"]), secrets, 320)
				if nodeType != "" && excMsg != "" {
					summary = sanitizeLine(nodeType+"："+excMsg, secrets, wp.MaxErrorMsgBytes)
				} else if excMsg != "" {
					summary = excMsg
				}
				if summary != "" {
					errSummary = summary
				}
			}
			if evName != "" && len(stepEvents) < wp.MaxStepEvents {
				nodeID := ""
				if evBody != nil {
					nodeID = sanitizeLine(asString(evBody["node_id"]), secrets, 128)
				}
				stepEvents = append(stepEvents, wp.StepEvent{
					Event:     evName,
					NodeID:    nodeID,
					Status:    string(runStatus),
					Timestamp: ts,
					Summary:   summary,
				})
			}
		}
	}

	if runStatus == wp.StatusFailed && errSummary == "" {
		errSummary = "ComfyUI 节点图执行失败。"
	}

	artifacts, mediaSummaries := extractComfyMediaArtifacts(promptID, entry["outputs"], secrets)
	outputsObj := map[string]any{
		"promptId":      promptID,
		"artifactCount": len(artifacts),
		"media":         mediaSummaries,
	}
	scrubbedOut := client.ScrubValue(outputsObj)
	rawOut, _ := json.Marshal(scrubbedOut)

	var durationMS int64
	if startedAt != "" && finishedAt != "" {
		if t1, err1 := time.Parse(time.RFC3339Nano, startedAt); err1 == nil {
			if t2, err2 := time.Parse(time.RFC3339Nano, finishedAt); err2 == nil && t2.After(t1) {
				durationMS = t2.Sub(t1).Milliseconds()
			}
		}
	}

	var metrics *wp.RunMetrics
	if len(stepEvents) > 0 || durationMS > 0 {
		metrics = &wp.RunMetrics{
			TotalSteps: int64(len(stepEvents)),
			DurationMS: durationMS,
		}
	}

	return wp.RunReceipt{
		Status:        runStatus,
		ExternalRunID: promptID,
		WorkflowRef:   wfRef,
		StartedAt:     startedAt,
		FinishedAt:    finishedAt,
		Outputs:       json.RawMessage(rawOut),
		StepEvents:    stepEvents,
		Metrics:       metrics,
		Artifacts:     artifacts,
		ErrorCode:     errCode,
		ErrorSummary:  errSummary,
		Retryable:     false,
	}
}

func extractComfyMediaArtifacts(promptID string, rawOutputs any, secrets map[string]string) ([]wp.ArtifactRef, []map[string]string) {
	outputsMap, ok := rawOutputs.(map[string]any)
	if !ok || len(outputsMap) == 0 {
		return nil, []map[string]string{}
	}
	nodeIDs := make([]string, 0, len(outputsMap))
	for nid := range outputsMap {
		nodeIDs = append(nodeIDs, nid)
	}
	sort.Strings(nodeIDs)

	var artifacts []wp.ArtifactRef
	summaries := make([]map[string]string, 0)
	mediaSections := []struct {
		key  string
		kind string
	}{
		{"images", "image"},
		{"gifs", "video"},
		{"videos", "video"},
		{"audio", "audio"},
	}

	for _, nodeID := range nodeIDs {
		nodeOut, ok := outputsMap[nodeID].(map[string]any)
		if !ok || nodeOut == nil {
			continue
		}
		cleanNodeID := sanitizeLine(nodeID, secrets, 64)
		for _, sec := range mediaSections {
			for _, rawItem := range asSlice(nodeOut[sec.key]) {
				if len(artifacts) >= wp.MaxArtifacts {
					break
				}
				item, ok := rawItem.(map[string]any)
				if !ok || item == nil {
					continue
				}
				filename, okName := sanitizeComfyFilename(asString(item["filename"]), secrets)
				if !okName {
					continue
				}
				subfolder := sanitizeComfySubfolder(asString(item["subfolder"]), secrets)
				storageType := sanitizeComfyStorageType(asString(item["type"]))
				mimeType, mediaKind := inferComfyMediaType(filename, sec.kind)

				meta := map[string]string{
					"filename":    filename,
					"storageType": storageType,
					"mediaKind":   mediaKind,
					"promptId":    sanitizeLine(promptID, secrets, 128),
				}
				if subfolder != "" {
					meta["subfolder"] = subfolder
				}
				if cleanNodeID != "" {
					meta["nodeId"] = cleanNodeID
				}

				artifacts = append(artifacts, wp.ArtifactRef{
					ID:       fmt.Sprintf("media-%d", len(artifacts)+1),
					Kind:     wp.ArtifactMediaRef,
					Title:    filename,
					MimeType: mimeType,
					Metadata: meta,
				})
				summaries = append(summaries, meta)
			}
		}
	}
	return artifacts, summaries
}

func sanitizeComfyFilename(raw string, secrets map[string]string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.Contains(trimmed, "..") || strings.ContainsAny(trimmed, `/\:`) {
		return "", false
	}
	if wp.CheckNoSecretLeak(trimmed, secrets) != nil {
		return "", false
	}
	if !safeFilenameRe.MatchString(trimmed) {
		return "", false
	}
	return trimmed, true
}

func sanitizeComfySubfolder(raw string, secrets map[string]string) string {
	trimmed := strings.Trim(strings.TrimSpace(raw), "/")
	if trimmed == "" || strings.Contains(trimmed, "..") || strings.ContainsAny(trimmed, `\:`) {
		return ""
	}
	if wp.CheckNoSecretLeak(trimmed, secrets) != nil {
		return ""
	}
	if !safeSubfolderRe.MatchString(trimmed) {
		return ""
	}
	return trimmed
}

func sanitizeComfyStorageType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "output", "temp", "input":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "output"
	}
}

func inferComfyMediaType(filename, fallbackKind string) (string, string) {
	switch strings.ToLower(path.Ext(filename)) {
	case ".png":
		return "image/png", "image"
	case ".jpg", ".jpeg":
		return "image/jpeg", "image"
	case ".webp":
		return "image/webp", "image"
	case ".gif":
		return "image/gif", "image"
	case ".mp4":
		return "video/mp4", "video"
	case ".webm":
		return "video/webm", "video"
	case ".mov":
		return "video/quicktime", "video"
	case ".wav":
		return "audio/wav", "audio"
	case ".mp3":
		return "audio/mpeg", "audio"
	case ".flac":
		return "audio/flac", "audio"
	case ".ogg":
		return "audio/ogg", "audio"
	default:
		if fallbackKind == "audio" {
			return "audio/wav", "audio"
		}
		if fallbackKind == "video" {
			return "video/mp4", "video"
		}
		return "image/png", "image"
	}
}

func extractTemplateIDFromPromptTuple(rawPrompt any) string {
	tuple := asSlice(rawPrompt)
	if len(tuple) < 4 {
		return ""
	}
	extra, ok := tuple[3].(map[string]any)
	if !ok || extra == nil {
		return ""
	}
	id := strings.TrimSpace(asString(extra["aboard_template_id"]))
	if !safeIDRe.MatchString(id) {
		return ""
	}
	return id
}

func parseComfyTimestamp(v any) string {
	f, ok := extractFloat(v)
	if !ok || f <= 0 {
		return ""
	}
	iv := int64(f)
	if iv > 1_000_000_000_000 {
		return time.UnixMilli(iv).UTC().Format(time.RFC3339)
	}
	return time.Unix(iv, 0).UTC().Format(time.RFC3339)
}

func (p *comfyProvider) GetRun(ctx context.Context, req wp.GetRunRequest) (wp.RunReceipt, error) {
	if !safeIDRe.MatchString(req.ExternalRunID) {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "ComfyUI 任务标识（prompt_id）格式无效。")
	}
	client, _, token, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.RunReceipt{}, err
	}

	rec, found, histErr := p.fetchHistoryRun(ctx, client, token, req.ExternalRunID, req.WorkflowRef, req.Secrets)
	if histErr != nil {
		var pErr *wp.ProviderError
		if errors.As(histErr, &pErr) {
			return wp.RunReceipt{}, pErr
		}
		return p.unknownReceipt(req.OperationID, "", req.WorkflowRef, req.ExternalRunID, 0,
			"get_run_transport_error", "查询 ComfyUI 运行历史时发生异常。", req.Secrets), nil
	}
	if found {
		return rec, nil
	}

	if qStatus, inQueue := p.lookupPromptQueueStatus(ctx, client, token, req.ExternalRunID); inQueue {
		return wp.RunReceipt{
			Status:        qStatus,
			ExternalRunID: req.ExternalRunID,
			WorkflowRef:   req.WorkflowRef,
		}, nil
	}
	return p.unknownReceipt(req.OperationID, "", req.WorkflowRef, req.ExternalRunID, 200,
		"not_in_queue_or_history", "在 ComfyUI 当前队列与历史记录中均未找到该任务，可能已被取消或清理。", req.Secrets), nil
}

func (p *comfyProvider) ListRuns(ctx context.Context, req wp.ListRunsRequest) (wp.ListRunsResult, error) {
	client, parsed, token, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.ListRunsResult{}, err
	}
	offset, err := decodeCursor(req.Cursor)
	if err != nil {
		return wp.ListRunsResult{}, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	wfFilter := strings.TrimSpace(req.WorkflowRef)
	if wfFilter == "" {
		wfFilter = strings.TrimSpace(req.Filters["workflowRef"])
	}
	statusFilter := req.Status
	if statusFilter == "" && strings.TrimSpace(req.Filters["status"]) != "" {
		statusFilter = wp.RunStatus(strings.TrimSpace(req.Filters["status"]))
	}

	tplNames := make(map[string]string, len(parsed.templates))
	for _, tpl := range parsed.templates {
		tplNames[tpl.ID] = sanitizeLine(tpl.Name, req.Secrets, 256)
	}

	type rankedRun struct {
		rank    int // 0=running, 1=queued, 2=history
		seqNum  int64
		summary wp.RunSummary
	}
	byID := make(map[string]rankedRun)

	// 1. Read /queue (running + pending).
	if qStatus, qRaw, qErr := p.doJSON(ctx, client, token, http.MethodGet, "/queue", nil, nil); qErr == nil && qStatus >= 200 && qStatus < 300 {
		if qDoc, decErr := decodeMap(qRaw); decErr == nil {
			addQueueList := func(rawList any, st wp.RunStatus, rank int) {
				for _, entry := range asSlice(rawList) {
					tuple := asSlice(entry)
					if len(tuple) < 2 {
						continue
					}
					pid := strings.TrimSpace(asString(tuple[1]))
					if !safeIDRe.MatchString(pid) {
						continue
					}
					seq, _ := extractFloat(tuple[0])
					wfRef := extractTemplateIDFromPromptTuple(tuple)
					byID[pid] = rankedRun{
						rank:   rank,
						seqNum: int64(seq),
						summary: wp.RunSummary{
							ExternalRunID: pid,
							WorkflowRef:   wfRef,
							WorkflowName:  tplNames[wfRef],
							Status:        st,
						},
					}
				}
			}
			addQueueList(qDoc["queue_running"], wp.StatusRunning, 0)
			addQueueList(qDoc["queue_pending"], wp.StatusQueued, 1)
		}
	} else if qStatus == http.StatusUnauthorized || qStatus == http.StatusForbidden {
		return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeAuthFailed, "ComfyUI 鉴权未通过。")
	}

	// 2. Read /history?max_items=100 (completed/failed).
	hStatus, hRaw, hErr := p.doJSON(ctx, client, token, http.MethodGet, "/history", url.Values{"max_items": {"100"}}, nil)
	if hErr != nil && len(byID) == 0 {
		if errors.Is(hErr, egress.ErrSSRFBlocked) {
			return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeSSRFBlocked, "目标地址被安全策略拦截。")
		}
		return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeUnavailable, "读取 ComfyUI 历史记录失败。")
	}
	if hStatus == http.StatusUnauthorized || hStatus == http.StatusForbidden {
		return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeAuthFailed, "ComfyUI 鉴权未通过。")
	}
	if hErr == nil && hStatus >= 200 && hStatus < 300 {
		if hDoc, decErr := decodeMap(hRaw); decErr == nil {
			for pid, rawEntry := range hDoc {
				if !safeIDRe.MatchString(pid) {
					continue
				}
				entry, ok := rawEntry.(map[string]any)
				if !ok || entry == nil {
					continue
				}
				rec := buildReceiptFromHistory(pid, entry, "", client, req.Secrets)
				var seqNum int64
				if tuple := asSlice(entry["prompt"]); len(tuple) >= 1 {
					if seq, ok := extractFloat(tuple[0]); ok {
						seqNum = int64(seq)
					}
				}
				var durMS int64
				if rec.Metrics != nil {
					durMS = rec.Metrics.DurationMS
				}
				byID[pid] = rankedRun{
					rank:   2,
					seqNum: seqNum,
					summary: wp.RunSummary{
						ExternalRunID: pid,
						WorkflowRef:   rec.WorkflowRef,
						WorkflowName:  tplNames[rec.WorkflowRef],
						Status:        rec.Status,
						StartedAt:     rec.StartedAt,
						FinishedAt:    rec.FinishedAt,
						DurationMS:    durMS,
						ErrorSummary:  rec.ErrorSummary,
					},
				}
			}
		}
	}

	items := make([]rankedRun, 0, len(byID))
	for _, item := range byID {
		if wfFilter != "" && item.summary.WorkflowRef != wfFilter {
			continue
		}
		if statusFilter != "" && item.summary.Status != statusFilter {
			continue
		}
		items = append(items, item)
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].rank != items[j].rank {
			return items[i].rank < items[j].rank
		}
		if items[i].summary.StartedAt != items[j].summary.StartedAt {
			return items[i].summary.StartedAt > items[j].summary.StartedAt
		}
		if items[i].seqNum != items[j].seqNum {
			return items[i].seqNum > items[j].seqNum
		}
		return items[i].summary.ExternalRunID > items[j].summary.ExternalRunID
	})

	if offset >= len(items) {
		return wp.ListRunsResult{Runs: []wp.RunSummary{}}, nil
	}
	end := min(offset+limit, len(items))
	page := make([]wp.RunSummary, 0, end-offset)
	for _, item := range items[offset:end] {
		page = append(page, item.summary)
	}
	nextCursor := ""
	if end < len(items) {
		nextCursor = encodeCursor(end)
	}
	return wp.ListRunsResult{
		Runs:       page,
		NextCursor: nextCursor,
	}, nil
}

func (p *comfyProvider) CancelRun(ctx context.Context, req wp.CancelRunRequest) (wp.CancelResult, error) {
	if !safeIDRe.MatchString(req.ExternalRunID) {
		return wp.CancelResult{}, wp.NewProviderError(wp.CodeInvalidInput, "取消任务需要有效的 prompt_id。")
	}
	client, _, token, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.CancelResult{}, err
	}

	unknownCancel := func(httpStatus int, outcome, msg string) wp.CancelResult {
		cleanMsg := sanitizeLine(msg, req.Secrets, wp.MaxErrorMsgBytes)
		return wp.CancelResult{
			Status:        wp.StatusUnknown,
			Canceled:      false,
			ExternalRunID: req.ExternalRunID,
			ErrorCode:     wp.CodeUnavailable,
			ErrorSummary:  cleanMsg,
			Retryable:     false,
			Investigation: &wp.InvestigationReceipt{
				OperationID:   req.OperationID,
				ExternalRunID: req.ExternalRunID,
				HTTPStatus:    httpStatus,
				Outcome:       outcome,
				Summary:       cleanMsg,
				CheckedAt:     p.now().Format("2006-01-02T15:04:05Z"),
			},
		}
	}

	qStatus, inQueue := p.lookupPromptQueueStatus(ctx, client, token, req.ExternalRunID)
	if !inQueue {
		if histRec, found, histErr := p.fetchHistoryRun(ctx, client, token, req.ExternalRunID, req.WorkflowRef, req.Secrets); histErr == nil && found && histRec.Status.IsTerminal() {
			if histRec.Status == wp.StatusCanceled {
				return wp.CancelResult{
					Status:        wp.StatusCanceled,
					Canceled:      true,
					ExternalRunID: req.ExternalRunID,
				}, nil
			}
			return wp.CancelResult{
				Status:        histRec.Status,
				Canceled:      false,
				ExternalRunID: req.ExternalRunID,
				ErrorSummary:  "任务已到达终态，无需再次取消。",
				Retryable:     false,
			}, nil
		}
		return unknownCancel(200, "cancel_target_not_found", "当前 ComfyUI 队列中未找到该任务，取消结果未确认。"), nil
	}

	var status int
	var callErr error
	if qStatus == wp.StatusQueued {
		status, _, callErr = p.doJSON(ctx, client, token, http.MethodPost, "/queue", nil, map[string]any{
			"delete": []string{req.ExternalRunID},
		})
	} else {
		status, _, callErr = p.doJSON(ctx, client, token, http.MethodPost, "/interrupt", nil, map[string]any{
			"prompt_id": req.ExternalRunID,
		})
	}

	if callErr != nil {
		if errors.Is(callErr, egress.ErrSSRFBlocked) {
			return wp.CancelResult{}, wp.NewProviderError(wp.CodeSSRFBlocked, "目标地址被安全策略拦截。")
		}
		return unknownCancel(status, "cancel_transport_error", "发送 ComfyUI 取消指令后发生网络异常，任务状态未确认。"), nil
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return wp.CancelResult{
			Status:        qStatus,
			Canceled:      false,
			ExternalRunID: req.ExternalRunID,
			ErrorCode:     wp.CodeAuthFailed,
			ErrorSummary:  fmt.Sprintf("ComfyUI 鉴权失败（HTTP %d）。", status),
			Retryable:     false,
		}, nil
	}
	if status < 200 || status >= 300 {
		return unknownCancel(status, "cancel_upstream_error", fmt.Sprintf("ComfyUI 取消接口返回 HTTP %d，任务状态未确认。", status)), nil
	}
	return wp.CancelResult{
		Status:        wp.StatusCanceled,
		Canceled:      true,
		ExternalRunID: req.ExternalRunID,
	}, nil
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		if math.Trunc(x) == x {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return ""
	}
}
