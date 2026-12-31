package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/egress"
)

func formatCozeRunID(workflowID, executeID string) string {
	executeID = strings.TrimSpace(executeID)
	workflowID = strings.TrimSpace(workflowID)
	if executeID == "" {
		return ""
	}
	if workflowID != "" && !strings.Contains(executeID, ":") {
		return workflowID + ":" + executeID
	}
	return executeID
}

func splitCozeRunID(externalRunID, fallbackWorkflowRef string) (string, string) {
	ext := strings.TrimSpace(externalRunID)
	wf := strings.TrimSpace(fallbackWorkflowRef)
	if left, right, ok := strings.Cut(ext, ":"); ok && left != "" && right != "" {
		if wf == "" {
			wf = left
		}
		return wf, right
	}
	return wf, ext
}

func (p *cozeProvider) unknownReceipt(
	operationID, idempotencyKey, workflowRef, externalRunID string,
	httpStatus int,
	outcome, summary string,
	stepEvents []wp.StepEvent,
	eventsTruncated bool,
	metrics *wp.RunMetrics,
	secrets map[string]string,
) wp.RunReceipt {
	cleanSummary := sanitizeLine(summary, secrets, wp.MaxErrorMsgBytes)
	if cleanSummary == "" {
		cleanSummary = "Coze 执行结果无法确认，已保留现场请勿盲目重发。"
	}
	return wp.RunReceipt{
		Status:          wp.StatusUnknown,
		ExternalRunID:   sanitizeLine(externalRunID, secrets, 256),
		WorkflowRef:     workflowRef,
		StepEvents:      stepEvents,
		EventsTruncated: eventsTruncated,
		Metrics:         metrics,
		ErrorCode:       wp.CodeUnavailable,
		ErrorSummary:    cleanSummary,
		Retryable:       false,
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

func (p *cozeProvider) StartRun(ctx context.Context, req wp.StartRunRequest) (wp.RunReceipt, error) {
	if !safeIDRe.MatchString(req.WorkflowRef) {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "Coze 工作流标识格式无效。")
	}
	client, parsed, token, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.RunReceipt{}, err
	}

	var rawInputs map[string]any
	if err := wp.DecodeStrictWithLimit(req.Inputs, &rawInputs, wp.MaxInputsBytes); err != nil || rawInputs == nil {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "运行参数必须为合法 JSON 对象。")
	}
	parameters := normalizeCozeParameters(rawInputs)

	payload := map[string]any{
		"workflow_id": req.WorkflowRef,
		"parameters":  parameters,
		"ext": map[string]string{
			"aboard_idempotency_key": req.IdempotencyKey,
		},
	}
	if cfgWF, ok := findConfiguredWorkflow(parsed.configured, req.WorkflowRef); ok && cfgWF.AppID != "" {
		payload["app_id"] = cfgWF.AppID
	}

	switch req.Mode {
	case wp.DispatchStream:
		return p.runCozeStream(ctx, client, token, "/v1/workflow/stream_run", payload, req.OperationID, req.IdempotencyKey, req.WorkflowRef, "", req.Secrets)
	case wp.DispatchAsync:
		payload["is_async"] = true
		return p.runCozeOnce(ctx, client, token, payload, true, req.OperationID, req.IdempotencyKey, req.WorkflowRef, req.Secrets)
	case wp.DispatchSync:
		payload["is_async"] = false
		return p.runCozeOnce(ctx, client, token, payload, false, req.OperationID, req.IdempotencyKey, req.WorkflowRef, req.Secrets)
	default:
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "不支持的执行模式。")
	}
}

func normalizeCozeParameters(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		if s, ok := v.(string); ok {
			trimmed := strings.TrimSpace(s)
			if len(trimmed) >= 2 && ((trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}') || (trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']')) {
				var parsed any
				dec := json.NewDecoder(strings.NewReader(trimmed))
				dec.UseNumber()
				if dec.Decode(&parsed) == nil {
					var trailing any
					if errors.Is(dec.Decode(&trailing), io.EOF) {
						out[k] = parsed
						continue
					}
				}
			}
		}
		out[k] = v
	}
	return out
}

func (p *cozeProvider) runCozeOnce(
	ctx context.Context,
	client *egress.Client,
	token string,
	payload map[string]any,
	isAsync bool,
	operationID, idempotencyKey, workflowRef string,
	secrets map[string]string,
) (wp.RunReceipt, error) {
	started := p.now()
	status, env, _, callErr := p.doJSON(ctx, client, token, http.MethodPost, "/v1/workflow/run", nil, payload)
	durationMS := max(int64(0), p.now().Sub(started).Milliseconds())
	if callErr != nil {
		if errors.Is(callErr, egress.ErrSSRFBlocked) {
			return wp.RunReceipt{}, wp.NewProviderError(wp.CodeSSRFBlocked, "目标地址被安全策略拦截。")
		}
		return p.unknownReceipt(operationID, idempotencyKey, workflowRef, "", status, "transport_ambiguous",
			"向 Coze 提交运行后发生网络异常或响应畸形，结果未确认，请先查询历史记录。", nil, false, nil, secrets), nil
	}

	if status == http.StatusUnauthorized || status == http.StatusForbidden || isCozeAuthCode(envCode(env)) {
		return wp.RunReceipt{
			Status:       wp.StatusFailed,
			WorkflowRef:  workflowRef,
			ErrorCode:    wp.CodeAuthFailed,
			ErrorSummary: cozeErrSummary(status, env, secrets, "Coze 鉴权失败，请求已被拒绝"),
			Retryable:    false,
		}, nil
	}
	if status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests {
		return wp.RunReceipt{
			Status:       wp.StatusFailed,
			WorkflowRef:  workflowRef,
			ErrorCode:    wp.CodeInvalidInput,
			ErrorSummary: cozeErrSummary(status, env, secrets, "Coze 拒绝了本次运行请求"),
			Retryable:    false,
		}, nil
	}
	if status < 200 || status >= 300 {
		return p.unknownReceipt(operationID, idempotencyKey, workflowRef, "", status, "upstream_ambiguous",
			cozeErrSummary(status, env, secrets, "Coze 返回不确定状态，请先核查运行历史"), nil, false, nil, secrets), nil
	}
	if envCode(env) != 0 {
		if isCozeClientRejection(status, envCode(env)) {
			return wp.RunReceipt{
				Status:       wp.StatusFailed,
				WorkflowRef:  workflowRef,
				ErrorCode:    wp.CodeInvalidInput,
				ErrorSummary: cozeErrSummary(status, env, secrets, "Coze 工作流参数校验未通过"),
				Retryable:    false,
			}, nil
		}
		return p.unknownReceipt(operationID, idempotencyKey, workflowRef, "", status, "upstream_error_ambiguous",
			cozeErrSummary(status, env, secrets, "Coze 返回业务异常码，无法确认是否已触发副作用"), nil, false, nil, secrets), nil
	}

	execID := strings.TrimSpace(env.ExecuteID)
	if !safeIDRe.MatchString(execID) {
		return p.unknownReceipt(operationID, idempotencyKey, workflowRef, "", status, "missing_execute_id",
			"Coze 响应缺少有效的 execute_id，已保留为未知状态以防重复触发。", nil, false, nil, secrets), nil
	}

	externalRunID := formatCozeRunID(workflowRef, execID)
	artifacts := buildCozeDebugArtifacts(env.DebugURL, secrets)

	if isAsync {
		return wp.RunReceipt{
			Status:        wp.StatusQueued,
			ExternalRunID: externalRunID,
			WorkflowRef:   workflowRef,
			StartedAt:     started.Format("2006-01-02T15:04:05Z"),
			Artifacts:     artifacts,
		}, nil
	}

	outputsJSON := decodeCozeOutputObject(env.Data, client)
	totalTokens := env.Token
	if env.Usage != nil && env.Usage.TokenCount > 0 {
		totalTokens = env.Usage.TokenCount
	}
	return wp.RunReceipt{
		Status:        wp.StatusSucceeded,
		ExternalRunID: externalRunID,
		WorkflowRef:   workflowRef,
		StartedAt:     started.Format("2006-01-02T15:04:05Z"),
		FinishedAt:    p.now().Format("2006-01-02T15:04:05Z"),
		Outputs:       outputsJSON,
		Metrics: &wp.RunMetrics{
			TotalTokens: max(int64(0), totalTokens),
			DurationMS:  durationMS,
		},
		Artifacts: artifacts,
	}, nil
}

func decodeCozeOutputObject(raw json.RawMessage, client *egress.Client) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`{}`)
	}
	var val any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&val); err != nil {
		return json.RawMessage(`{}`)
	}
	if strVal, ok := val.(string); ok {
		inner := strings.TrimSpace(strVal)
		if inner == "" {
			return json.RawMessage(`{}`)
		}
		var nested any
		dec2 := json.NewDecoder(strings.NewReader(inner))
		dec2.UseNumber()
		if dec2.Decode(&nested) == nil {
			val = nested
		} else {
			val = map[string]any{"output": inner}
		}
	}
	obj, ok := val.(map[string]any)
	if !ok || obj == nil {
		obj = map[string]any{"result": val}
	}
	scrubbed := client.ScrubValue(obj)
	encoded, err := json.Marshal(scrubbed)
	if err != nil || len(encoded) > wp.MaxOutputsBytes {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(encoded)
}

func buildCozeDebugArtifacts(debugURL string, secrets map[string]string) []wp.ArtifactRef {
	cleanURL := safeExternalURL(debugURL, secrets)
	if cleanURL == "" {
		return nil
	}
	return []wp.ArtifactRef{
		{
			ID:    "coze-debug-url",
			Kind:  wp.ArtifactExternalLink,
			Title: "Coze 调试与追踪链接",
			URL:   cleanURL,
		},
	}
}

func (p *cozeProvider) runCozeStream(
	ctx context.Context,
	client *egress.Client,
	token string,
	route string,
	payload map[string]any,
	operationID, idempotencyKey, workflowRef, priorExternalRunID string,
	secrets map[string]string,
) (wp.RunReceipt, error) {
	started := p.now()
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "无法序列化流式请求负载。")
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, client.EndpointURL(route, nil), bytes.NewReader(rawBody))
	if err != nil {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "无法构建 Coze 流式请求。")
	}
	httpReq.Header.Set("Authorization", "Bearer "+token)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.GetBody = nil

	resp, err := client.DoStream(httpReq)
	if err != nil {
		if errors.Is(err, egress.ErrSSRFBlocked) {
			return wp.RunReceipt{}, wp.NewProviderError(wp.CodeSSRFBlocked, "目标地址被安全策略拦截。")
		}
		return p.unknownReceipt(operationID, idempotencyKey, workflowRef, priorExternalRunID, 0, "stream_transport_error",
			"Coze 流式请求连接中断，无法确认远端是否已执行，请先查询运行历史。", nil, false, nil, secrets), nil
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		rawErr, _ := egress.ReadBoundedBody(resp.Body, 64<<10)
		var env cozeEnvelope
		_ = json.Unmarshal(rawErr, &env)
		return wp.RunReceipt{
			Status:        wp.StatusFailed,
			ExternalRunID: priorExternalRunID,
			WorkflowRef:   workflowRef,
			ErrorCode:     wp.CodeAuthFailed,
			ErrorSummary:  cozeErrSummary(resp.StatusCode, &env, secrets, "Coze 鉴权失败"),
			Retryable:     false,
		}, nil
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout && resp.StatusCode != http.StatusTooManyRequests {
		rawErr, _ := egress.ReadBoundedBody(resp.Body, 64<<10)
		var env cozeEnvelope
		_ = json.Unmarshal(rawErr, &env)
		return wp.RunReceipt{
			Status:        wp.StatusFailed,
			ExternalRunID: priorExternalRunID,
			WorkflowRef:   workflowRef,
			ErrorCode:     wp.CodeInvalidInput,
			ErrorSummary:  cozeErrSummary(resp.StatusCode, &env, secrets, "Coze 拒绝了流式运行请求"),
			Retryable:     false,
		}, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return p.unknownReceipt(operationID, idempotencyKey, workflowRef, priorExternalRunID, resp.StatusCode, "stream_upstream_error",
			fmt.Sprintf("Coze 流式接口返回 HTTP %d，结果未确认。", resp.StatusCode), nil, false, nil, secrets), nil
	}

	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaType == "application/json" {
		rawErr, readErr := egress.ReadBoundedBody(resp.Body, 256<<10)
		if readErr == nil {
			var env cozeEnvelope
			if json.Unmarshal(rawErr, &env) == nil && env.Code != 0 {
				if isCozeClientRejection(resp.StatusCode, env.Code) {
					return wp.RunReceipt{
						Status:        wp.StatusFailed,
						ExternalRunID: priorExternalRunID,
						WorkflowRef:   workflowRef,
						ErrorCode:     wp.CodeInvalidInput,
						ErrorSummary:  cozeErrSummary(resp.StatusCode, &env, secrets, "Coze 拒绝了本次请求"),
						Retryable:     false,
					}, nil
				}
			}
		}
		return p.unknownReceipt(operationID, idempotencyKey, workflowRef, priorExternalRunID, resp.StatusCode, "unexpected_content_type",
			"Coze 流式接口未返回预期事件流，结果未确认。", nil, false, nil, secrets), nil
	}

	return p.consumeCozeSSE(ctx, resp.Body, client, started, operationID, idempotencyKey, workflowRef, priorExternalRunID, secrets), nil
}

func (p *cozeProvider) consumeCozeSSE(
	ctx context.Context,
	body io.Reader,
	client *egress.Client,
	started interface{ Format(string) string },
	operationID, idempotencyKey, workflowRef, priorExternalRunID string,
	secrets map[string]string,
) wp.RunReceipt {
	progress := wp.ProgressFromContext(ctx)
	scanner := bufio.NewScanner(io.LimitReader(body, maxCozeStreamBytes))
	scanner.Buffer(make([]byte, 4096), 1<<20)

	var (
		eventName       string
		dataBuf         bytes.Buffer
		externalRunID   = priorExternalRunID
		stepEvents      []wp.StepEvent
		eventsTruncated bool
		messages        []string
		nodeOutputs     = map[string]any{}
		totalTokens     int64
		totalSteps      int64
		debugURL        string
		terminalFound   bool
		terminalReceipt wp.RunReceipt
	)

	emitProgress := func(ev wp.ProgressEvent) {
		if progress == nil {
			return
		}
		_ = progress.Emit(ctx, ev)
	}

	observeExecID := func(m map[string]any) {
		if id := strField(m, "execute_id", "executeId"); safeIDRe.MatchString(id) {
			externalRunID = formatCozeRunID(workflowRef, id)
		}
	}

	appendStep := func(se wp.StepEvent) {
		totalSteps++
		if len(stepEvents) < wp.MaxStepEvents {
			stepEvents = append(stepEvents, se)
		} else {
			eventsTruncated = true
		}
	}

	flushFrame := func() bool {
		if dataBuf.Len() == 0 {
			eventName = ""
			return true
		}
		rawFrame := bytes.TrimSpace(dataBuf.Bytes())
		evType := strings.TrimSpace(eventName)
		dataBuf.Reset()
		eventName = ""

		if len(rawFrame) == 0 || bytes.Equal(rawFrame, []byte("[DONE]")) {
			return true
		}
		var doc map[string]any
		dec := json.NewDecoder(bytes.NewReader(rawFrame))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil || doc == nil {
			return false
		}
		if scrubbed, ok := client.ScrubValue(doc).(map[string]any); ok && scrubbed != nil {
			doc = scrubbed
		}
		observeExecID(doc)
		if evType == "" {
			evType = strField(doc, "event")
		}
		if uObj, ok := doc["usage"].(map[string]any); ok && uObj != nil {
			if tc := intField(uObj, "token_count"); tc > 0 {
				totalTokens += tc
			}
		}

		switch strings.ToLower(evType) {
		case "message":
			nodeID := sanitizeLine(strField(doc, "node_id", "node_seq_id"), secrets, 128)
			nodeTitle := sanitizeLine(strField(doc, "node_title"), secrets, 256)
			if nodeTitle == "" {
				nodeTitle = "Coze 节点输出"
			}
			content := strField(doc, "content")
			cleanContent := sanitizeLine(content, secrets, 512)
			if content != "" {
				messages = append(messages, sanitizeMultiline(content, secrets, 16384))
				if nodeTitle != "" {
					nodeOutputs[nodeTitle] = sanitizeMultiline(content, secrets, 16384)
				}
			}
			statusLabel := "running"
			if fin, ok := doc["node_is_finish"].(bool); ok && fin {
				statusLabel = "finished"
			}
			appendStep(wp.StepEvent{
				Event:     "message",
				NodeID:    nodeID,
				Title:     nodeTitle,
				Status:    statusLabel,
				Timestamp: p.now().Format("2006-01-02T15:04:05Z"),
				Summary:   cleanContent,
			})
			emitProgress(wp.ProgressEvent{
				Type:          "node_message",
				Status:        wp.StatusRunning,
				ExternalRunID: externalRunID,
				NodeID:        nodeID,
				Title:         nodeTitle,
				Message:       cleanContent,
				Step:          int(min(totalSteps, 10000)),
				Timestamp:     p.now().Format("2006-01-02T15:04:05Z"),
			})

		case "interrupt":
			pending := buildCozePendingInput(doc, secrets)
			if pending == nil {
				return false
			}
			nodeID := sanitizeLine(strField(doc, "node_id"), secrets, 128)
			appendStep(wp.StepEvent{
				Event:     "interrupt",
				NodeID:    nodeID,
				Title:     pending.Title,
				Status:    "waiting_input",
				Timestamp: p.now().Format("2006-01-02T15:04:05Z"),
				Summary:   sanitizeLine(pending.Instructions, secrets, wp.MaxErrorMsgBytes),
			})
			emitProgress(wp.ProgressEvent{
				Type:          "interrupt",
				Status:        wp.StatusWaitingInput,
				ExternalRunID: externalRunID,
				NodeID:        nodeID,
				Title:         pending.Title,
				Message:       sanitizeLine(pending.Instructions, secrets, wp.MaxSummaryBytes),
				Step:          int(min(totalSteps, 10000)),
				Timestamp:     p.now().Format("2006-01-02T15:04:05Z"),
			})
			terminalFound = true
			terminalReceipt = wp.RunReceipt{
				Status:          wp.StatusWaitingInput,
				ExternalRunID:   externalRunID,
				WorkflowRef:     workflowRef,
				StepEvents:      stepEvents,
				EventsTruncated: eventsTruncated,
				Metrics: &wp.RunMetrics{
					TotalSteps:  totalSteps,
					TotalTokens: totalTokens,
				},
				PendingInput: pending,
			}
			return false

		case "error":
			errCode := intField(doc, "error_code", "code")
			errMsg := sanitizeLine(strField(doc, "error_message", "msg", "message"), secrets, wp.MaxErrorMsgBytes)
			if errMsg == "" {
				errMsg = "Coze 流式执行返回错误。"
			}
			appendStep(wp.StepEvent{
				Event:     "error",
				Status:    "failed",
				Timestamp: p.now().Format("2006-01-02T15:04:05Z"),
				Summary:   errMsg,
			})
			emitProgress(wp.ProgressEvent{
				Type:          "error",
				Status:        wp.StatusFailed,
				ExternalRunID: externalRunID,
				Message:       errMsg,
				Step:          int(min(totalSteps, 10000)),
				Timestamp:     p.now().Format("2006-01-02T15:04:05Z"),
			})
			terminalFound = true
			if errCode >= 5000 && errCode < 6000 {
				terminalReceipt = p.unknownReceipt(operationID, idempotencyKey, workflowRef, externalRunID, 200, "stream_server_error",
					errMsg, stepEvents, eventsTruncated, &wp.RunMetrics{TotalSteps: totalSteps, TotalTokens: totalTokens}, secrets)
			} else {
				terminalReceipt = wp.RunReceipt{
					Status:          wp.StatusFailed,
					ExternalRunID:   externalRunID,
					WorkflowRef:     workflowRef,
					FinishedAt:      p.now().Format("2006-01-02T15:04:05Z"),
					StepEvents:      stepEvents,
					EventsTruncated: eventsTruncated,
					Metrics: &wp.RunMetrics{
						TotalSteps:  totalSteps,
						TotalTokens: totalTokens,
					},
					ErrorCode:    wp.CodePluginError,
					ErrorSummary: errMsg,
					Retryable:    false,
				}
			}
			return false

		case "done":
			if d := strField(doc, "debug_url"); d != "" {
				debugURL = d
			}
			outputsObj := buildStreamOutputs(messages, nodeOutputs, client)
			appendStep(wp.StepEvent{
				Event:     "done",
				Title:     "工作流执行完成",
				Status:    "succeeded",
				Timestamp: p.now().Format("2006-01-02T15:04:05Z"),
			})
			emitProgress(wp.ProgressEvent{
				Type:          "done",
				Status:        wp.StatusSucceeded,
				ExternalRunID: externalRunID,
				Title:         "工作流执行完成",
				Step:          int(min(totalSteps, 10000)),
				Timestamp:     p.now().Format("2006-01-02T15:04:05Z"),
			})
			terminalFound = true
			terminalReceipt = wp.RunReceipt{
				Status:          wp.StatusSucceeded,
				ExternalRunID:   externalRunID,
				WorkflowRef:     workflowRef,
				FinishedAt:      p.now().Format("2006-01-02T15:04:05Z"),
				Outputs:         outputsObj,
				StepEvents:      stepEvents,
				EventsTruncated: eventsTruncated,
				Metrics: &wp.RunMetrics{
					TotalSteps:  totalSteps,
					TotalTokens: totalTokens,
				},
				Artifacts: buildCozeDebugArtifacts(debugURL, secrets),
			}
			return false

		case "ping", "":
			return true
		default:
			appendStep(wp.StepEvent{
				Event:     sanitizeLine(evType, secrets, 64),
				Status:    "running",
				Timestamp: p.now().Format("2006-01-02T15:04:05Z"),
			})
		}
		return true
	}

	malformed := false
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			if !flushFrame() {
				if !terminalFound {
					malformed = true
				}
				break
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			eventName = value
		case "data":
			if dataBuf.Len() > 0 {
				dataBuf.WriteByte('\n')
			}
			dataBuf.WriteString(value)
		}
	}

	if terminalFound {
		return terminalReceipt
	}
	outcome := "stream_truncated"
	summary := "Coze 流式输出在收到终态事件前中断，结果未确认，请先查询运行历史。"
	if malformed {
		outcome = "stream_malformed"
		summary = "Coze 流式事件包含畸形数据，结果未确认，请先查询运行历史。"
	} else if scanner.Err() != nil {
		outcome = "stream_read_error"
	}
	_ = started
	return p.unknownReceipt(operationID, idempotencyKey, workflowRef, externalRunID, 200, outcome, summary,
		stepEvents, eventsTruncated, &wp.RunMetrics{TotalSteps: totalSteps, TotalTokens: totalTokens}, secrets)
}

func buildStreamOutputs(messages []string, nodeOutputs map[string]any, client *egress.Client) json.RawMessage {
	if len(messages) == 1 {
		trimmed := strings.TrimSpace(messages[0])
		if len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' {
			return decodeCozeOutputObject(json.RawMessage(trimmed), client)
		}
	}
	obj := map[string]any{}
	if len(messages) > 0 {
		obj["content"] = strings.Join(messages, "\n")
	}
	if len(nodeOutputs) > 0 {
		obj["nodes"] = nodeOutputs
	}
	scrubbed := client.ScrubValue(obj)
	encoded, err := json.Marshal(scrubbed)
	if err != nil || len(encoded) > wp.MaxOutputsBytes {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(encoded)
}

func buildCozePendingInput(doc map[string]any, secrets map[string]string) *wp.PendingInput {
	intObj := doc
	if nested, ok := doc["interrupt_data"].(map[string]any); ok && nested != nil {
		intObj = nested
	}
	eventID := sanitizeLine(strField(intObj, "event_id", "eventId"), secrets, 256)
	if eventID == "" {
		return nil
	}
	intTypeNum := intField(intObj, "type", "interrupt_type")
	if intTypeNum <= 0 {
		intTypeNum = 2
	}
	intTypeStr := strconv.FormatInt(intTypeNum, 10)
	title := sanitizeLine(strField(doc, "node_title", "title"), secrets, 256)
	if title == "" {
		title = "Coze 人工确认节点"
	}

	rawData := strField(intObj, "data")
	instructions := ""
	var options []string
	if rawData != "" {
		var parsed map[string]any
		dec := json.NewDecoder(strings.NewReader(rawData))
		dec.UseNumber()
		if dec.Decode(&parsed) == nil && parsed != nil {
			instructions = sanitizeMultiline(strField(parsed, "content", "question", "prompt", "message"), secrets, 4096)
			if rawOpts, ok := parsed["options"].([]any); ok {
				for _, o := range rawOpts {
					switch x := o.(type) {
					case string:
						if clean := sanitizeLine(x, secrets, 128); clean != "" {
							options = append(options, clean)
						}
					case map[string]any:
						if clean := sanitizeLine(strField(x, "name", "label", "value"), secrets, 128); clean != "" {
							options = append(options, clean)
						}
					}
				}
			}
		} else {
			instructions = sanitizeMultiline(rawData, secrets, 4096)
		}
	}
	if instructions == "" {
		instructions = "请补充确认信息以恢复 Coze 工作流执行。"
	}

	answerProp := wp.OptionProperty{
		Type:        "string",
		Title:       "回复内容",
		Description: "提交给 Coze 中断节点的恢复输入。",
		UIWidget:    wp.WidgetTextarea,
		MaxLength:   8192,
	}
	var actions []wp.PendingInputAction
	if len(options) > 0 {
		dedup := make([]string, 0, min(len(options), wp.MaxPendingInputActions))
		seen := make(map[string]struct{}, len(options))
		for _, opt := range options {
			if _, dup := seen[opt]; dup {
				continue
			}
			seen[opt] = struct{}{}
			dedup = append(dedup, opt)
			if len(dedup) < wp.MaxPendingInputActions {
				actions = append(actions, wp.PendingInputAction{
					ID:    fmt.Sprintf("option-%d", len(dedup)),
					Label: opt,
					Style: "primary",
				})
			}
		}
		answerProp.Enum = dedup
		answerProp.UIWidget = wp.WidgetSelect
	} else {
		actions = []wp.PendingInputAction{
			{ID: "resume", Label: "提交并继续", Style: "primary"},
		}
	}

	schema := wp.OptionsSchema{
		Type: "object",
		Properties: map[string]wp.OptionProperty{
			"answer": answerProp,
		},
		Required:             []string{"answer"},
		AdditionalProperties: false,
	}
	return &wp.PendingInput{
		InterruptID:   eventID,
		InterruptType: intTypeStr,
		Title:         title,
		Instructions:  instructions,
		InputSchema:   &schema,
		Actions:       actions,
	}
}

func (p *cozeProvider) ResumeRun(ctx context.Context, req wp.ResumeRunRequest) (wp.RunReceipt, error) {
	workflowID, _ := splitCozeRunID(req.ExternalRunID, req.WorkflowRef)
	if !safeIDRe.MatchString(workflowID) {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "恢复 Coze 中断需要有效的 workflowRef 或包含工作流 ID 的运行标识。")
	}
	if strings.TrimSpace(req.InterruptID) == "" {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "恢复 Coze 中断需要有效的 interruptId（event_id）。")
	}
	client, _, token, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.RunReceipt{}, err
	}

	interruptType := 2
	if strings.TrimSpace(req.InterruptType) != "" {
		if parsedType, parseErr := strconv.Atoi(strings.TrimSpace(req.InterruptType)); parseErr == nil && parsedType > 0 {
			interruptType = parsedType
		}
	}

	resumeData := extractResumeData(req.Inputs, req.ActionID)
	payload := map[string]any{
		"workflow_id":    workflowID,
		"event_id":       strings.TrimSpace(req.InterruptID),
		"resume_data":    resumeData,
		"interrupt_type": interruptType,
	}
	return p.runCozeStream(ctx, client, token, "/v1/workflow/stream_resume", payload, req.OperationID, req.IdempotencyKey, workflowID, req.ExternalRunID, req.Secrets)
}

func extractResumeData(rawInputs json.RawMessage, actionID string) string {
	if len(bytes.TrimSpace(rawInputs)) > 0 {
		var m map[string]any
		dec := json.NewDecoder(bytes.NewReader(rawInputs))
		dec.UseNumber()
		if dec.Decode(&m) == nil && len(m) > 0 {
			if s, ok := m["resume_data"].(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
			if s, ok := m["answer"].(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
			if encoded, err := json.Marshal(m); err == nil {
				return string(encoded)
			}
		}
	}
	if strings.TrimSpace(actionID) != "" {
		return strings.TrimSpace(actionID)
	}
	return "confirm"
}

func mapCozeHistoryStatus(raw string) wp.RunStatus {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "success", "succeeded", "completed":
		return wp.StatusSucceeded
	case "running", "in_progress":
		return wp.StatusRunning
	case "queued", "pending":
		return wp.StatusQueued
	case "fail", "failed", "error":
		return wp.StatusFailed
	case "interrupted", "waiting", "waiting_input":
		return wp.StatusWaitingInput
	case "canceled", "cancelled", "stopped":
		return wp.StatusCanceled
	default:
		return wp.StatusUnknown
	}
}

func (p *cozeProvider) GetRun(ctx context.Context, req wp.GetRunRequest) (wp.RunReceipt, error) {
	workflowID, executeID := splitCozeRunID(req.ExternalRunID, req.WorkflowRef)
	if !safeIDRe.MatchString(workflowID) || !safeIDRe.MatchString(executeID) {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "查询 Coze 运行状态需要有效的 workflowId 与 executeId。")
	}
	client, _, token, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.RunReceipt{}, err
	}

	route := "/v1/workflows/" + url.PathEscape(workflowID) + "/run_histories/" + url.PathEscape(executeID)
	status, env, _, callErr := p.doJSON(ctx, client, token, http.MethodGet, route, nil, nil)
	if callErr != nil {
		if errors.Is(callErr, egress.ErrSSRFBlocked) {
			return wp.RunReceipt{}, wp.NewProviderError(wp.CodeSSRFBlocked, "目标地址被安全策略拦截。")
		}
		return p.unknownReceipt(req.OperationID, "", workflowID, formatCozeRunID(workflowID, executeID), status,
			"get_run_transport_error", "查询 Coze 运行历史时发生网络异常。", nil, false, nil, req.Secrets), nil
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden || isCozeAuthCode(envCode(env)) {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeAuthFailed, cozeErrSummary(status, env, req.Secrets, "Coze 鉴权失败"))
	}
	if isCozeNotFound(status, envCode(env)) {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeNotFound, "未找到对应的 Coze 运行记录。")
	}
	if status < 200 || status >= 300 || envCode(env) != 0 {
		return p.unknownReceipt(req.OperationID, "", workflowID, formatCozeRunID(workflowID, executeID), status,
			"get_run_upstream_error", cozeErrSummary(status, env, req.Secrets, "查询 Coze 运行状态失败"), nil, false, nil, req.Secrets), nil
	}

	records := extractCozeHistoryRecords(env.Data)
	if len(records) == 0 {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeNotFound, "未找到对应的 Coze 运行历史记录。")
	}
	rec := records[0]
	for _, cand := range records {
		if strField(cand, "execute_id", "executeId") == executeID {
			rec = cand
			break
		}
	}

	runStatus := mapCozeHistoryStatus(strField(rec, "execute_status", "status"))
	extRunID := formatCozeRunID(workflowID, executeID)
	startedAt := parseCozeTimestamp(rec["create_time"])
	finishedAt := ""
	if runStatus.IsTerminal() {
		finishedAt = parseCozeTimestamp(rec["update_time"])
	}
	var outputs json.RawMessage
	if rawOut, ok := rec["output"]; ok && rawOut != nil {
		if encoded, err := json.Marshal(rawOut); err == nil {
			outputs = decodeCozeOutputObject(encoded, client)
		}
	}
	errSummary := ""
	errCode := ""
	if runStatus == wp.StatusFailed {
		errSummary = sanitizeLine(strField(rec, "error_message", "msg"), req.Secrets, wp.MaxErrorMsgBytes)
		if errSummary == "" {
			errSummary = "Coze 工作流运行失败。"
		}
		errCode = wp.CodePluginError
	}

	var totalTokens int64
	if uObj, ok := rec["usage"].(map[string]any); ok && uObj != nil {
		totalTokens = intField(uObj, "token_count")
	}
	var metrics *wp.RunMetrics
	if totalTokens > 0 {
		metrics = &wp.RunMetrics{TotalTokens: totalTokens}
	}

	return wp.RunReceipt{
		Status:        runStatus,
		ExternalRunID: extRunID,
		WorkflowRef:   workflowID,
		StartedAt:     startedAt,
		FinishedAt:    finishedAt,
		Outputs:       outputs,
		Metrics:       metrics,
		Artifacts:     buildCozeDebugArtifacts(strField(rec, "debug_url"), req.Secrets),
		ErrorCode:     errCode,
		ErrorSummary:  errSummary,
		Retryable:     false,
	}, nil
}

func extractCozeHistoryRecords(raw json.RawMessage) []map[string]any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var arr []any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&arr); err == nil {
		return toMapSlice(arr)
	}
	var obj map[string]any
	dec2 := json.NewDecoder(bytes.NewReader(trimmed))
	dec2.UseNumber()
	if err := dec2.Decode(&obj); err == nil && obj != nil {
		for _, k := range []string{"items", "run_histories", "list", "data"} {
			if sub, ok := obj[k].([]any); ok {
				return toMapSlice(sub)
			}
		}
		if strField(obj, "execute_id", "executeId") != "" {
			return []map[string]any{obj}
		}
	}
	return nil
}

func (p *cozeProvider) ListRuns(ctx context.Context, req wp.ListRunsRequest) (wp.ListRunsResult, error) {
	client, parsed, token, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.ListRunsResult{}, err
	}
	cur, err := decodeCursor(req.Cursor)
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

	targetWF := strings.TrimSpace(req.WorkflowRef)
	if targetWF == "" {
		targetWF = strings.TrimSpace(req.Filters["workflowRef"])
	}
	statusFilter := req.Status
	if statusFilter == "" && strings.TrimSpace(req.Filters["status"]) != "" {
		statusFilter = wp.RunStatus(strings.TrimSpace(req.Filters["status"]))
	}

	var workflowIDs []string
	if targetWF != "" {
		if !safeIDRe.MatchString(targetWF) {
			return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeInvalidInput, "筛选的工作流 ID 格式无效。")
		}
		workflowIDs = []string{targetWF}
	} else if len(parsed.configured) > 0 {
		for i := 0; i < len(parsed.configured) && i < 5; i++ {
			workflowIDs = append(workflowIDs, parsed.configured[i].WorkflowID)
		}
	} else if parsed.raw.SpaceID != "" {
		listRes, listErr := p.ListWorkflows(ctx, wp.ListWorkflowsRequest{
			WorkspaceID: req.WorkspaceID,
			OperationID: req.OperationID,
			Config:      req.Config,
			Secrets:     req.Secrets,
			ProxyURL:    req.ProxyURL,
			Limit:       5,
		})
		if listErr != nil {
			return wp.ListRunsResult{}, listErr
		}
		for _, wf := range listRes.Workflows {
			workflowIDs = append(workflowIDs, wf.WorkflowRef)
		}
	}

	if len(workflowIDs) == 0 {
		return wp.ListRunsResult{Runs: []wp.RunSummary{}}, nil
	}

	var allRuns []wp.RunSummary
	for _, wfID := range workflowIDs {
		q := url.Values{
			"page_num":  {"1"},
			"page_size": {strconv.Itoa(limit)},
		}
		route := "/v1/workflows/" + url.PathEscape(wfID) + "/run_histories"
		status, env, _, callErr := p.doJSON(ctx, client, token, http.MethodGet, route, q, nil)
		if callErr != nil {
			if len(workflowIDs) == 1 {
				return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeUnavailable, "拉取 Coze 运行历史失败。")
			}
			continue
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden || isCozeAuthCode(envCode(env)) {
			return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeAuthFailed, cozeErrSummary(status, env, req.Secrets, "Coze 鉴权失败"))
		}
		if status < 200 || status >= 300 || envCode(env) != 0 {
			if len(workflowIDs) == 1 && !isCozeNotFound(status, envCode(env)) {
				return wp.ListRunsResult{}, wp.NewProviderError(wp.CodeUnavailable, cozeErrSummary(status, env, req.Secrets, "拉取 Coze 运行历史失败"))
			}
			continue
		}
		for _, rec := range extractCozeHistoryRecords(env.Data) {
			execID := strField(rec, "execute_id", "executeId")
			if !safeIDRe.MatchString(execID) {
				continue
			}
			runStatus := mapCozeHistoryStatus(strField(rec, "execute_status", "status"))
			if statusFilter != "" && runStatus != statusFilter {
				continue
			}
			startedAt := parseCozeTimestamp(rec["create_time"])
			finishedAt := ""
			if runStatus.IsTerminal() {
				finishedAt = parseCozeTimestamp(rec["update_time"])
			}
			errSummary := ""
			if runStatus == wp.StatusFailed {
				errSummary = sanitizeLine(strField(rec, "error_message", "msg"), req.Secrets, wp.MaxErrorMsgBytes)
			}
			allRuns = append(allRuns, wp.RunSummary{
				ExternalRunID: formatCozeRunID(wfID, execID),
				WorkflowRef:   wfID,
				Status:        runStatus,
				StartedAt:     startedAt,
				FinishedAt:    finishedAt,
				ErrorSummary:  errSummary,
				ExternalURL:   safeExternalURL(strField(rec, "debug_url"), req.Secrets),
			})
		}
	}

	sort.Slice(allRuns, func(i, j int) bool {
		if allRuns[i].StartedAt != allRuns[j].StartedAt {
			return allRuns[i].StartedAt > allRuns[j].StartedAt
		}
		return allRuns[i].ExternalRunID > allRuns[j].ExternalRunID
	})

	offset := cur.Offset
	if offset >= len(allRuns) {
		return wp.ListRunsResult{Runs: []wp.RunSummary{}}, nil
	}
	end := min(offset+limit, len(allRuns))
	nextCursor := ""
	if end < len(allRuns) {
		nextCursor = encodeCursor(pageCursor{Offset: end})
	}
	return wp.ListRunsResult{
		Runs:       allRuns[offset:end],
		NextCursor: nextCursor,
	}, nil
}
