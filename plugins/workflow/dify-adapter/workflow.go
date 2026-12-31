package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"regexp"
	"strings"
	"time"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
)

var eventCodeRe = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

func (p *difyProvider) StartRun(ctx context.Context, req wp.StartRunRequest) (wp.RunReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.RunReceipt{}, err
	}
	if req.VersionPin != "" && !safeID.MatchString(req.VersionPin) {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "invalid Dify versionPin")
	}
	var inputs object
	if wp.DecodeStrictWithLimit(req.Inputs, &inputs, wp.MaxInputsBytes) != nil || inputs == nil {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "inputs must be a valid JSON object")
	}

	user := resolveDifyUser(req.User, req.WorkspaceID)
	respMode := "blocking"
	stream := false
	switch req.Mode {
	case wp.DispatchSync:
		respMode = "blocking"
	case wp.DispatchStream:
		respMode = "streaming"
		stream = true
	default:
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "Dify supports sync and stream dispatch modes only")
	}

	route := "/workflows/run"
	if req.VersionPin != "" {
		route = "/workflows/" + req.VersionPin + "/run"
	}
	payload := object{
		"inputs":        inputs,
		"user":          user,
		"response_mode": respMode,
	}

	out := p.newUnknownReceipt(req.WorkflowRef, req.OperationID, req.IdempotencyKey)

	if stream {
		res, outcome, sendErr := c.send(ctx, route, nil, payload, true)
		if sendErr != nil {
			return wp.RunReceipt{}, sendErr
		}
		if res == nil {
			p.applyHTTPFailure(&out, outcome)
			return out, nil
		}
		defer res.Body.Close()
		mt, _, mtErr := mime.ParseMediaType(res.Header.Get("Content-Type"))
		if mtErr != nil || mt != "text/event-stream" {
			out.ErrorCode = wp.CodeUnavailable
			out.ErrorSummary = "Dify streaming response did not return text/event-stream"
			out.Investigation.HTTPStatus = outcome.httpStatus
			out.Investigation.Outcome = "invalid_stream_content_type"
			out.Investigation.Summary = out.ErrorSummary
			return out, nil
		}
		if leakErr := p.consumeStream(ctx, c, res.Body, req.VersionPin, &out); leakErr != nil {
			return wp.RunReceipt{}, leakErr
		}
		return out, nil
	}

	doc, outcome, fetchErr := c.fetch(ctx, route, nil, payload)
	if fetchErr != nil {
		return wp.RunReceipt{}, fetchErr
	}
	if doc == nil {
		p.applyHTTPFailure(&out, outcome)
		return out, nil
	}
	if observeDifyIDs(&out, doc) {
		p.applyDifyRunData(c, &out, obj(doc["data"]), req.VersionPin, "")
	} else {
		out.ErrorCode = wp.CodeUnavailable
		out.ErrorSummary = "Conflicting Dify run identifiers; do not resend"
		out.Investigation.Outcome = "id_conflict"
		out.Investigation.Summary = out.ErrorSummary
	}
	syncInvestigationHandles(&out)
	return out, nil
}

func (p *difyProvider) GetRun(ctx context.Context, req wp.GetRunRequest) (wp.RunReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.RunReceipt{}, err
	}
	if !safeID.MatchString(req.ExternalRunID) {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "invalid Dify externalRunId")
	}

	doc, outcome, fetchErr := c.fetch(ctx, "/workflows/run/"+req.ExternalRunID, nil, nil)
	if fetchErr != nil {
		return wp.RunReceipt{}, fetchErr
	}
	if doc == nil {
		if outcome.notFound || outcome.authFailed {
			return wp.RunReceipt{}, wp.NewProviderError(outcome.errCode, outcome.summary)
		}
		out := p.newUnknownReceipt(req.WorkflowRef, req.OperationID, "")
		out.ExternalRunID = req.ExternalRunID
		p.applyHTTPFailure(&out, outcome)
		syncInvestigationHandles(&out)
		return out, nil
	}

	out := p.newUnknownReceipt(req.WorkflowRef, req.OperationID, "")
	out.ExternalRunID = req.ExternalRunID
	if str(doc["id"]) != req.ExternalRunID || !observeDifyIDs(&out, doc) {
		out.ErrorCode = wp.CodeUnavailable
		out.ErrorSummary = "Dify run response identifier did not match requested externalRunId"
		out.Investigation.Outcome = "id_mismatch"
		out.Investigation.Summary = out.ErrorSummary
		syncInvestigationHandles(&out)
		return out, nil
	}
	p.applyDifyRunData(c, &out, doc, "", "")
	syncInvestigationHandles(&out)
	return out, nil
}

func (p *difyProvider) CancelRun(ctx context.Context, req wp.CancelRunRequest) (wp.CancelResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.CancelResult{}, err
	}
	taskID := strings.TrimSpace(req.CancelToken)
	if !safeID.MatchString(taskID) {
		return wp.CancelResult{}, wp.NewProviderError(wp.CodeInvalidInput, "Dify cancel_run requires a valid cancelToken (task_id)")
	}
	user := resolveDifyUser(req.User, req.WorkspaceID)

	doc, outcome, fetchErr := c.fetch(ctx, "/workflows/tasks/"+taskID+"/stop", nil, object{"user": user})
	if fetchErr != nil {
		return wp.CancelResult{}, fetchErr
	}
	if doc == nil {
		inv := &wp.InvestigationReceipt{
			OperationID:   req.OperationID,
			ExternalRunID: req.ExternalRunID,
			CancelToken:   taskID,
			HTTPStatus:    outcome.httpStatus,
			Summary:       outcome.summary,
			CheckedAt:     p.nowUTC().Format(time.RFC3339),
		}
		if outcome.rejected {
			inv.Outcome = "rejected"
			return wp.CancelResult{
				Status:        wp.StatusFailed,
				Canceled:      false,
				ExternalRunID: req.ExternalRunID,
				CancelToken:   taskID,
				ErrorCode:     outcome.errCode,
				ErrorSummary:  outcome.summary,
				Retryable:     false,
				Investigation: inv,
			}, nil
		}
		inv.Outcome = "unknown"
		return wp.CancelResult{
			Status:        wp.StatusUnknown,
			Canceled:      false,
			ExternalRunID: req.ExternalRunID,
			CancelToken:   taskID,
			ErrorCode:     outcome.errCode,
			ErrorSummary:  outcome.summary,
			Retryable:     false,
			Investigation: inv,
		}, nil
	}

	if str(doc["result"]) == "success" {
		return wp.CancelResult{
			Status:        wp.StatusCanceled,
			Canceled:      true,
			ExternalRunID: req.ExternalRunID,
			CancelToken:   taskID,
		}, nil
	}

	// C-07: Any non-"success" confirmation leaves stop state ambiguous.
	msg := "Dify did not confirm the stop request"
	return wp.CancelResult{
		Status:        wp.StatusUnknown,
		Canceled:      false,
		ExternalRunID: req.ExternalRunID,
		CancelToken:   taskID,
		ErrorCode:     wp.CodeUnavailable,
		ErrorSummary:  msg,
		Retryable:     false,
		Investigation: &wp.InvestigationReceipt{
			OperationID:   req.OperationID,
			ExternalRunID: req.ExternalRunID,
			CancelToken:   taskID,
			HTTPStatus:    outcome.httpStatus,
			Outcome:       "unconfirmed_stop",
			Summary:       msg,
			CheckedAt:     p.nowUTC().Format(time.RFC3339),
		},
	}, nil
}

func (p *difyProvider) newUnknownReceipt(workflowRef, operationID, idempotencyKey string) wp.RunReceipt {
	return wp.RunReceipt{
		Status:       wp.StatusUnknown,
		WorkflowRef:  workflowRef,
		ErrorCode:    wp.CodeUnavailable,
		ErrorSummary: "No confirmed Dify result; do not resend automatically",
		Retryable:    false,
		Investigation: &wp.InvestigationReceipt{
			OperationID:    operationID,
			IdempotencyKey: idempotencyKey,
			Outcome:        "unknown",
			Summary:        "No confirmed Dify result; do not resend automatically",
			CheckedAt:      p.nowUTC().Format(time.RFC3339),
		},
	}
}

func (p *difyProvider) applyHTTPFailure(out *wp.RunReceipt, outcome httpOutcome) {
	out.ErrorCode = outcome.errCode
	out.ErrorSummary = outcome.summary
	out.Retryable = false
	if out.Investigation != nil {
		out.Investigation.HTTPStatus = outcome.httpStatus
		out.Investigation.Summary = outcome.summary
	}
	if outcome.rejected {
		out.Status = wp.StatusFailed
		if out.Investigation != nil {
			out.Investigation.Outcome = "rejected"
		}
	} else {
		out.Status = wp.StatusUnknown
		if out.Investigation != nil {
			out.Investigation.Outcome = "unknown"
		}
	}
}

// keepID enforces monotonic identity preservation: once observed, a handle must
// never be overwritten by a different value.
func keepID(dst *string, value any) bool {
	if value == nil {
		return true
	}
	id := str(value)
	if !safeID.MatchString(id) || (*dst != "" && *dst != id) {
		return false
	}
	*dst = id
	return true
}

func observeDifyIDs(out *wp.RunReceipt, doc object) bool {
	return keepID(&out.CancelToken, doc["task_id"]) && keepID(&out.ExternalRunID, doc["workflow_run_id"])
}

func syncInvestigationHandles(out *wp.RunReceipt) {
	if out.Investigation == nil {
		return
	}
	if out.ExternalRunID != "" {
		out.Investigation.ExternalRunID = out.ExternalRunID
	}
	if out.CancelToken != "" {
		out.Investigation.CancelToken = out.CancelToken
	}
}

func mapDifyRunStatus(raw string) wp.RunStatus {
	switch raw {
	case "succeeded":
		return wp.StatusSucceeded
	case "running":
		return wp.StatusRunning
	case "pending", "queued":
		return wp.StatusQueued
	case "paused":
		return wp.StatusWaitingInput
	case "stopped":
		return wp.StatusCanceled
	case "failed", "partial-succeeded", "partial_succeeded":
		return wp.StatusFailed
	default:
		return wp.StatusUnknown
	}
}

func (p *difyProvider) applyDifyRunData(c *difyClient, out *wp.RunReceipt, data object, versionPin, event string) {
	if data == nil || !keepID(&out.ExternalRunID, data["id"]) || out.ExternalRunID == "" ||
		!keepID(&out.Version, data["workflow_id"]) || (versionPin != "" && out.Version != versionPin) {
		out.Status = wp.StatusUnknown
		out.Retryable = false
		out.ErrorCode = wp.CodeUnavailable
		out.ErrorSummary = "Missing or inconsistent Dify run identity"
		if out.Investigation != nil {
			out.Investigation.Outcome = "id_conflict"
			out.Investigation.Summary = out.ErrorSummary
		}
		return
	}

	rawStatus := str(data["status"])
	if event == "workflow_paused" {
		if rawStatus != "" && rawStatus != "paused" {
			return
		}
		rawStatus = "paused"
	}

	totalSteps := nonNegInt64(data["total_steps"])
	totalTokens := nonNegInt64(data["total_tokens"])
	durationMS := elapsedSecondsToMS(data["elapsed_time"])
	createdAt := nonNegInt64(data["created_at"])
	finishedAt := nonNegInt64(data["finished_at"])
	if durationMS == 0 && createdAt > 0 && finishedAt >= createdAt {
		durationMS = (finishedAt - createdAt) * 1000
	}
	if createdAt > 0 {
		out.StartedAt = unixSecondsToRFC3339(createdAt)
	}
	if finishedAt > 0 {
		out.FinishedAt = unixSecondsToRFC3339(finishedAt)
	}
	if totalSteps > 0 || totalTokens > 0 || durationMS > 0 {
		out.Metrics = &wp.RunMetrics{
			TotalSteps:  totalSteps,
			TotalTokens: totalTokens,
			DurationMS:  durationMS,
		}
	}

	if data["outputs"] != nil {
		outputsMap := obj(data["outputs"])
		if outputsMap == nil {
			out.Status = wp.StatusUnknown
			out.Retryable = false
			out.ErrorCode = wp.CodeUnavailable
			out.ErrorSummary = "Invalid Dify outputs payload"
			return
		}
		rawOut, err := json.Marshal(outputsMap)
		if err != nil || len(rawOut) > wp.MaxOutputsBytes {
			out.Status = wp.StatusUnknown
			out.Retryable = false
			out.ErrorCode = wp.CodeUnavailable
			out.ErrorSummary = "Oversized or unserializable Dify outputs"
			return
		}
		out.Outputs = rawOut
	}

	canonical := mapDifyRunStatus(rawStatus)
	switch canonical {
	case wp.StatusSucceeded:
		if data["outputs"] == nil || (data["error"] != nil && str(data["error"]) != "") {
			out.Status = wp.StatusUnknown
			out.Retryable = false
			out.ErrorCode = wp.CodeUnavailable
			out.ErrorSummary = "Inconsistent Dify succeeded receipt"
			return
		}
		out.Status = wp.StatusSucceeded
		out.ErrorCode = ""
		out.ErrorSummary = ""
		out.Retryable = false
		out.Investigation = nil
	case wp.StatusWaitingInput:
		out.Status = wp.StatusWaitingInput
		out.ErrorCode = ""
		out.ErrorSummary = ""
		out.Retryable = false
		out.Investigation = nil
		out.PendingInput = &wp.PendingInput{
			InterruptID:   out.ExternalRunID,
			InterruptType: "dify_pause",
			Title:         "Dify 工作流已暂停等待人工处理",
			Instructions:  "该运行在 Dify 端处于暂停状态，请在 Dify 完成对应表单或人工确认后再回查最新状态。",
		}
	case wp.StatusQueued, wp.StatusRunning:
		out.Status = canonical
		out.ErrorCode = ""
		out.ErrorSummary = ""
		out.Retryable = false
		out.Investigation = nil
	case wp.StatusCanceled:
		out.Status = wp.StatusCanceled
		out.ErrorCode = ""
		out.ErrorSummary = ""
		out.Retryable = false
		out.Investigation = nil
	case wp.StatusFailed:
		out.Status = wp.StatusFailed
		out.Retryable = false
		out.ErrorCode = wp.CodePluginError
		errMsg := c.redact(str(data["error"]))
		if errMsg == "" {
			errMsg = "Dify workflow did not complete successfully"
		}
		out.ErrorSummary = errMsg
		if out.Investigation != nil {
			out.Investigation.Outcome = "failed"
			out.Investigation.Summary = errMsg
		}
	default:
		out.Status = wp.StatusUnknown
		out.Retryable = false
		out.ErrorCode = wp.CodeUnavailable
		out.ErrorSummary = "Unrecognized Dify workflow status"
	}
}

// consumeStream reads bounded Dify SSE frames, emits sanitized streaming
// progress frames in real time via ProgressReporter, records bounded step
// summaries, and strictly preserves C-07 StatusUnknown on truncated, malformed,
// or identity-conflicting streams.
func (p *difyProvider) consumeStream(
	ctx context.Context,
	c *difyClient,
	body io.Reader,
	versionPin string,
	out *wp.RunReceipt,
) error {
	reporter := wp.ProgressFromContext(ctx)
	scanner := bufio.NewScanner(io.LimitReader(body, maxStreamBytes))
	scanner.Buffer(make([]byte, 4096), maxBodyBytes)

	var frame bytes.Buffer
	emitted := 0
	stepIdx := 0

	emitProgress := func(ev wp.ProgressEvent) error {
		if reporter == nil || emitted >= maxProgressEmits {
			return nil
		}
		if err := reporter.Emit(ctx, ev); err != nil {
			if errors.Is(err, wp.ErrSecretLeak) {
				return err
			}
			// Do not abort reading the upstream stream if progress budget is reached.
			emitted = maxProgressEmits
			return nil
		}
		emitted++
		return nil
	}

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) != 0 {
			if field, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				frame.Write(field)
				frame.WriteByte('\n')
			}
			continue
		}
		// Blank line commits one SSE event; ignore event-only pings.
		if frame.Len() == 0 {
			continue
		}
		doc := c.decodeObject(frame.Bytes())
		frame.Reset()
		if doc == nil || !observeDifyIDs(out, doc) {
			syncInvestigationHandles(out)
			return nil
		}
		eventName := sanitizeSingleLine(str(doc["event"]), 64)
		if eventName == "" {
			syncInvestigationHandles(out)
			return nil
		}

		data := obj(doc["data"])
		nodeID := sanitizeSingleLine(str(data["node_id"]), 128)
		title := sanitizeSingleLine(str(data["title"]), 256)
		rawStatus := sanitizeSingleLine(str(data["status"]), 64)
		nowStr := p.nowUTC().Format(time.RFC3339)

		if len(out.StepEvents) < maxStepEventsCap {
			out.StepEvents = append(out.StepEvents, wp.StepEvent{
				Event:     eventName,
				NodeID:    nodeID,
				Title:     title,
				Status:    rawStatus,
				Timestamp: nowStr,
			})
		} else {
			out.EventsTruncated = true
		}

		stepIdx++
		evType := strings.ToLower(eventName)
		if !eventCodeRe.MatchString(evType) {
			evType = "step_event"
		}

		switch eventName {
		case "workflow_started":
			if !keepID(&out.ExternalRunID, data["id"]) || !keepID(&out.Version, data["workflow_id"]) ||
				(versionPin != "" && out.Version != "" && versionPin != out.Version) {
				syncInvestigationHandles(out)
				return nil
			}
			if err := emitProgress(wp.ProgressEvent{
				Type:          evType,
				Status:        wp.StatusRunning,
				ExternalRunID: out.ExternalRunID,
				Title:         title,
				Step:          min(stepIdx, 10000),
				Timestamp:     nowStr,
			}); err != nil {
				return err
			}
		case "workflow_finished", "workflow_paused":
			p.applyDifyRunData(c, out, data, versionPin, eventName)
			syncInvestigationHandles(out)
			if err := emitProgress(wp.ProgressEvent{
				Type:          evType,
				Status:        out.Status,
				ExternalRunID: out.ExternalRunID,
				Title:         title,
				Step:          min(stepIdx, 10000),
				Timestamp:     nowStr,
			}); err != nil {
				return err
			}
			return nil
		case "error":
			errMsg := c.redact(str(doc["message"]))
			if errMsg == "" {
				errMsg = "Dify stream returned an error"
			}
			out.Status = wp.StatusFailed
			out.Retryable = false
			out.ErrorCode = wp.CodePluginError
			out.ErrorSummary = errMsg
			if out.Investigation != nil {
				out.Investigation.Outcome = "stream_error"
				out.Investigation.Summary = errMsg
			}
			syncInvestigationHandles(out)
			if err := emitProgress(wp.ProgressEvent{
				Type:          "error",
				Status:        wp.StatusFailed,
				ExternalRunID: out.ExternalRunID,
				Message:       errMsg,
				Step:          min(stepIdx, 10000),
				Timestamp:     nowStr,
			}); err != nil {
				return err
			}
			return nil
		default:
			if err := emitProgress(wp.ProgressEvent{
				Type:          evType,
				Status:        wp.StatusRunning,
				ExternalRunID: out.ExternalRunID,
				NodeID:        nodeID,
				Title:         title,
				Step:          min(stepIdx, 10000),
				Timestamp:     nowStr,
			}); err != nil {
				return err
			}
		}
	}

	// Stream ended without a committed terminal/paused frame -> C-07 unknown.
	out.Status = wp.StatusUnknown
	out.Retryable = false
	out.ErrorCode = wp.CodeUnavailable
	out.ErrorSummary = "Dify stream ended before completion; do not resend automatically"
	if out.Investigation != nil {
		out.Investigation.Outcome = "stream_interrupted"
		out.Investigation.Summary = out.ErrorSummary
	}
	syncInvestigationHandles(out)
	return nil
}

func resolveDifyUser(user, workspaceID string) string {
	if clean := sanitizeSingleLine(user, 128); clean != "" {
		return clean
	}
	if clean := sanitizeSingleLine("aboard-"+workspaceID, 128); clean != "" {
		return clean
	}
	return "aboard-user"
}

func elapsedSecondsToMS(v any) int64 {
	f, ok := parseOptionalNumber(v)
	if !ok || f <= 0 {
		return 0
	}
	ms := math.Round(f * 1000)
	if ms < 0 || ms > float64(1<<53-1) {
		return 0
	}
	return int64(ms)
}
