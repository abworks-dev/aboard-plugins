package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"strings"
	"time"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
)

func (p *difyWorkflowProvider) StartRun(ctx context.Context, req wp.StartRunRequest) (wp.RunReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.RunReceipt{}, err
	}
	var inputs object
	if wp.DecodeStrictWithLimit(req.Inputs, &inputs, wp.MaxInputsBytes) != nil || inputs == nil {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "inputs must be a JSON object")
	}
	respMode := "blocking"
	stream := false
	switch req.Mode {
	case wp.DispatchSync:
		respMode = "blocking"
	case wp.DispatchStream:
		respMode = "streaming"
		stream = true
	default:
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "unsupported Dify dispatch mode")
	}
	user := sanitizeSingleLine(req.User, 128)
	if user == "" {
		user = sanitizeSingleLine("aboard-"+req.WorkspaceID, 128)
	}
	payload := object{"inputs": inputs, "user": user, "response_mode": respMode}
	out := wp.RunReceipt{
		Status: wp.StatusUnknown, WorkflowRef: req.WorkflowRef, ErrorCode: wp.CodeUnavailable,
		ErrorSummary: "No confirmed Dify workflow result; do not resend automatically", Retryable: false,
		Investigation: &wp.InvestigationReceipt{
			OperationID: req.OperationID, IdempotencyKey: req.IdempotencyKey, Outcome: "unknown",
			Summary: "No confirmed Dify workflow result; do not resend automatically", CheckedAt: p.nowUTC().Format(time.RFC3339),
		},
	}

	if stream {
		res, outcome, sendErr := c.send(ctx, "/workflows/run", nil, payload, true)
		if sendErr != nil {
			return wp.RunReceipt{}, sendErr
		}
		if res == nil {
			applyWFHTTPFailure(&out, outcome)
			return out, nil
		}
		defer func() { _ = res.Body.Close() }()
		mt, _, mtErr := mime.ParseMediaType(res.Header.Get("Content-Type"))
		if mtErr != nil || mt != "text/event-stream" {
			out.Investigation.HTTPStatus = outcome.httpStatus
			out.Investigation.Outcome = "invalid_stream_content_type"
			return out, nil
		}
		if err := p.consumeWFStream(ctx, c, res.Body, &out); err != nil {
			return wp.RunReceipt{}, err
		}
		return out, nil
	}

	doc, outcome, fetchErr := c.fetch(ctx, "/workflows/run", nil, payload)
	if fetchErr != nil {
		return wp.RunReceipt{}, fetchErr
	}
	if doc == nil {
		applyWFHTTPFailure(&out, outcome)
		return out, nil
	}
	out.CancelToken = sanitizeSingleLine(str(doc["task_id"]), 128)
	out.ExternalRunID = sanitizeSingleLine(str(doc["workflow_run_id"]), 128)
	p.applyWFRunData(c, &out, obj(doc["data"]))
	return out, nil
}

func (p *difyWorkflowProvider) GetRun(ctx context.Context, req wp.GetRunRequest) (wp.RunReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.RunReceipt{}, err
	}
	if !safeIDRe.MatchString(req.ExternalRunID) {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "invalid Dify externalRunId")
	}
	doc, outcome, fetchErr := c.fetch(ctx, "/workflows/run/"+req.ExternalRunID, nil, nil)
	if fetchErr != nil {
		return wp.RunReceipt{}, fetchErr
	}
	out := wp.RunReceipt{
		Status: wp.StatusUnknown, WorkflowRef: req.WorkflowRef, ExternalRunID: req.ExternalRunID,
		ErrorCode: wp.CodeUnavailable, ErrorSummary: "Unconfirmed Dify workflow run state", Retryable: false,
		Investigation: &wp.InvestigationReceipt{OperationID: req.OperationID, ExternalRunID: req.ExternalRunID, Outcome: "unknown", CheckedAt: p.nowUTC().Format(time.RFC3339)},
	}
	if doc == nil {
		applyWFHTTPFailure(&out, outcome)
		return out, nil
	}
	if str(doc["id"]) != req.ExternalRunID {
		return out, nil
	}
	p.applyWFRunData(c, &out, doc)
	return out, nil
}

func (p *difyWorkflowProvider) CancelRun(ctx context.Context, req wp.CancelRunRequest) (wp.CancelResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return wp.CancelResult{}, err
	}
	taskID := strings.TrimSpace(req.CancelToken)
	if !safeIDRe.MatchString(taskID) {
		return wp.CancelResult{}, wp.NewProviderError(wp.CodeInvalidInput, "Dify cancel_run requires valid cancelToken")
	}
	user := sanitizeSingleLine(req.User, 128)
	if user == "" {
		user = sanitizeSingleLine("aboard-"+req.WorkspaceID, 128)
	}
	doc, outcome, fetchErr := c.fetch(ctx, "/workflows/tasks/"+taskID+"/stop", nil, object{"user": user})
	if fetchErr != nil {
		return wp.CancelResult{}, fetchErr
	}
	if doc != nil && str(doc["result"]) == "success" {
		return wp.CancelResult{Status: wp.StatusCanceled, Canceled: true, ExternalRunID: req.ExternalRunID, CancelToken: taskID}, nil
	}
	inv := &wp.InvestigationReceipt{
		OperationID: req.OperationID, ExternalRunID: req.ExternalRunID, CancelToken: taskID,
		HTTPStatus: outcome.httpStatus, Outcome: "unknown", Summary: outcome.summary, CheckedAt: p.nowUTC().Format(time.RFC3339),
	}
	if outcome.rejected {
		inv.Outcome = "rejected"
		return wp.CancelResult{Status: wp.StatusFailed, Canceled: false, ExternalRunID: req.ExternalRunID, CancelToken: taskID, ErrorCode: outcome.errCode, ErrorSummary: outcome.summary, Retryable: false, Investigation: inv}, nil
	}
	return wp.CancelResult{Status: wp.StatusUnknown, Canceled: false, ExternalRunID: req.ExternalRunID, CancelToken: taskID, ErrorCode: wp.CodeUnavailable, ErrorSummary: "Dify did not confirm stop", Retryable: false, Investigation: inv}, nil
}

func applyWFHTTPFailure(out *wp.RunReceipt, outcome wfOutcome) {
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

func mapDifyWFStatus(raw string) wp.RunStatus {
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
	case "failed":
		return wp.StatusFailed
	default:
		return wp.StatusUnknown
	}
}

func (p *difyWorkflowProvider) applyWFRunData(c *wfClient, out *wp.RunReceipt, data object) {
	if data == nil {
		return
	}
	if id := sanitizeSingleLine(str(data["id"]), 128); safeIDRe.MatchString(id) {
		out.ExternalRunID = id
	}
	if wfID := sanitizeSingleLine(str(data["workflow_id"]), 128); safeIDRe.MatchString(wfID) {
		out.Version = wfID
	}
	if outputs := obj(data["outputs"]); outputs != nil {
		if rawOut, err := json.Marshal(outputs); err == nil && len(rawOut) <= wp.MaxOutputsBytes {
			out.Outputs = rawOut
		}
	}
	st := mapDifyWFStatus(str(data["status"]))
	switch st {
	case wp.StatusSucceeded:
		if out.Outputs == nil {
			return
		}
		out.Status = wp.StatusSucceeded
		out.ErrorCode = ""
		out.ErrorSummary = ""
		out.Retryable = false
		out.Investigation = nil
	case wp.StatusRunning, wp.StatusQueued, wp.StatusCanceled:
		out.Status = st
		out.ErrorCode = ""
		out.ErrorSummary = ""
		out.Retryable = false
		out.Investigation = nil
	case wp.StatusFailed:
		out.Status = wp.StatusFailed
		out.Retryable = false
		out.ErrorCode = wp.CodePluginError
		out.ErrorSummary = c.egress.RedactText(str(data["error"]), wp.MaxErrorMsgBytes)
		if out.ErrorSummary == "" {
			out.ErrorSummary = "Dify workflow execution failed"
		}
	}
}

func (p *difyWorkflowProvider) consumeWFStream(ctx context.Context, c *wfClient, body io.Reader, out *wp.RunReceipt) error {
	reporter := wp.ProgressFromContext(ctx)
	scanner := bufio.NewScanner(io.LimitReader(body, maxStreamBytes))
	scanner.Buffer(make([]byte, 4096), maxBodyBytes)
	var frame bytes.Buffer
	stepIdx := 0

	emit := func(ev wp.ProgressEvent) error {
		if reporter == nil || stepIdx > maxProgressEmits {
			return nil
		}
		if err := reporter.Emit(ctx, ev); err != nil && errors.Is(err, wp.ErrSecretLeak) {
			return err
		}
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
		if frame.Len() == 0 {
			continue
		}
		var doc object
		okDecode := wp.DecodeStrictWithLimit(frame.Bytes(), &doc, maxBodyBytes) == nil && doc != nil
		frame.Reset()
		if !okDecode {
			return nil
		}
		doc, _ = c.egress.ScrubValue(doc).(object)
		if tid := sanitizeSingleLine(str(doc["task_id"]), 128); safeIDRe.MatchString(tid) {
			out.CancelToken = tid
		}
		if rid := sanitizeSingleLine(str(doc["workflow_run_id"]), 128); safeIDRe.MatchString(rid) {
			out.ExternalRunID = rid
		}
		evName := sanitizeSingleLine(str(doc["event"]), 64)
		evType := strings.ToLower(evName)
		if !eventCodeRe.MatchString(evType) {
			evType = "step_event"
		}
		stepIdx++
		nowStr := p.nowUTC().Format(time.RFC3339)
		if evName == "workflow_finished" {
			p.applyWFRunData(c, out, obj(doc["data"]))
			return emit(wp.ProgressEvent{Type: evType, Status: out.Status, ExternalRunID: out.ExternalRunID, Step: stepIdx, Timestamp: nowStr})
		}
		if err := emit(wp.ProgressEvent{Type: evType, Status: wp.StatusRunning, ExternalRunID: out.ExternalRunID, Step: stepIdx, Timestamp: nowStr}); err != nil {
			return err
		}
	}
	return nil
}
