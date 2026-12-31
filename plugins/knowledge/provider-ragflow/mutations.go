package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
)

func (p *ragflowProvider) CreateDataset(ctx context.Context, req kp.CreateDatasetRequest) (kp.DatasetMutationReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.DatasetMutationReceipt{}, err
	}
	payload := object{"name": req.Name}
	if req.Description != "" {
		payload["description"] = req.Description
	}
	if len(req.Options) > 0 {
		var opts struct {
			ChunkMethod   string `json:"chunkMethod,omitempty"`
			ChunkTokenNum int    `json:"chunkTokenNum,omitempty"`
		}
		if kp.DecodeStrictWithLimit(req.Options, &opts, kp.MaxConfigBytes) != nil {
			return kp.DatasetMutationReceipt{}, kp.NewProviderError(kp.CodeInvalidInput, "invalid RAGFlow dataset options")
		}
		if opts.ChunkMethod != "" {
			payload["chunk_method"] = opts.ChunkMethod
		}
		if opts.ChunkTokenNum > 0 {
			payload["parser_config"] = object{"chunk_token_num": opts.ChunkTokenNum}
		}
	}

	doc, outcome, err := c.doJSON(ctx, http.MethodPost, "/datasets", nil, payload)
	if err != nil {
		return kp.DatasetMutationReceipt{}, err
	}
	if doc == nil {
		return p.datasetMutationFailure(req.OperationID, req.IdempotencyKey, outcome), nil
	}
	data := obj(doc["data"])
	id := sanitizeSingleLine(str(data["id"]), 128)
	name := sanitizeSingleLine(str(data["name"]), 256)
	if !safeIDRe.MatchString(id) {
		return p.datasetMutationUnknown(req.OperationID, req.IdempotencyKey, outcome.httpStatus, "RAGFlow create_dataset returned missing dataset id"), nil
	}
	if name == "" {
		name = req.Name
	}
	return kp.DatasetMutationReceipt{
		Status:     kp.StatusSucceeded,
		DatasetRef: id,
		Name:       name,
		Retryable:  false,
	}, nil
}

func (p *ragflowProvider) IngestDocument(ctx context.Context, req kp.IngestDocumentRequest) (kp.IngestJobReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.IngestJobReceipt{}, err
	}
	if req.InlineText == "" && req.ContentRef == "" {
		return kp.IngestJobReceipt{}, kp.NewProviderError(kp.CodeInvalidInput, "ingest_document requires inlineText or contentRef")
	}
	if err := emitProgressEvent(ctx, kp.ProgressEvent{
		Type:       "ingest_started",
		Status:     kp.StatusRunning,
		DatasetRef: req.DatasetRef,
		Stage:      "upload",
		Message:    "开始向 RAGFlow 上传文档",
		Timestamp:  p.nowUTC().Format(time.RFC3339),
	}); err != nil {
		return kp.IngestJobReceipt{}, err
	}

	route := "/datasets/" + url.PathEscape(req.DatasetRef) + "/documents"
	filename := safeUploadFilename(req.Title, req.MimeType)
	content := req.InlineText
	if content == "" {
		content = fmt.Sprintf("contentRef:%s", req.ContentRef)
	}
	doc, outcome, err := c.doMultipartFile(ctx, route, filename, content)
	if err != nil {
		return kp.IngestJobReceipt{}, err
	}
	if doc == nil {
		return p.ingestJobFailure(req.OperationID, req.IdempotencyKey, req.DatasetRef, "", outcome), nil
	}
	docID, status := extractUploadedRAGFlowDoc(doc["data"])
	if !safeIDRe.MatchString(docID) {
		return p.ingestJobUnknown(req.OperationID, req.IdempotencyKey, req.DatasetRef, "", outcome.httpStatus, "RAGFlow upload did not return a valid document id"), nil
	}
	jobID := "doc:" + req.DatasetRef + ":" + docID
	pct := 100
	if err := emitProgressEvent(ctx, kp.ProgressEvent{
		Type:          "ingest_uploaded",
		Status:        status,
		ExternalJobID: jobID,
		DatasetRef:    req.DatasetRef,
		DocumentID:    docID,
		Stage:         "uploaded",
		Message:       "RAGFlow 文档上传完成",
		Percent:       &pct,
		Timestamp:     p.nowUTC().Format(time.RFC3339),
	}); err != nil {
		return kp.IngestJobReceipt{}, err
	}
	return kp.IngestJobReceipt{
		Status:        status,
		ExternalJobID: jobID,
		DatasetRef:    req.DatasetRef,
		DocumentID:    docID,
		StartedAt:     p.nowUTC().Format(time.RFC3339),
		Retryable:     false,
	}, nil
}

func (p *ragflowProvider) TriggerParse(ctx context.Context, req kp.TriggerParseRequest) (kp.IngestJobReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.IngestJobReceipt{}, err
	}
	if err := emitProgressEvent(ctx, kp.ProgressEvent{
		Type:       "parse_requested",
		Status:     kp.StatusQueued,
		DatasetRef: req.DatasetRef,
		DocumentID: req.DocumentIDs[0],
		Stage:      "parse_trigger",
		Message:    "向 RAGFlow 提交文档解析任务",
		Timestamp:  p.nowUTC().Format(time.RFC3339),
	}); err != nil {
		return kp.IngestJobReceipt{}, err
	}
	route := "/datasets/" + url.PathEscape(req.DatasetRef) + "/chunks"
	doc, outcome, err := c.doJSON(ctx, http.MethodPost, route, nil, object{"document_ids": req.DocumentIDs})
	if err != nil {
		return kp.IngestJobReceipt{}, err
	}
	if doc == nil {
		return p.ingestJobFailure(req.OperationID, req.IdempotencyKey, req.DatasetRef, req.DocumentIDs[0], outcome), nil
	}
	jobID := "parse:" + req.DatasetRef + ":" + req.DocumentIDs[0]
	if dataObj := obj(doc["data"]); dataObj != nil {
		if jid := sanitizeSingleLine(str(dataObj["job_id"]), 128); safeIDRe.MatchString(jid) {
			jobID = jid
		}
	}
	pct := 15
	if err := emitProgressEvent(ctx, kp.ProgressEvent{
		Type:          "parse_queued",
		Status:        kp.StatusRunning,
		ExternalJobID: jobID,
		DatasetRef:    req.DatasetRef,
		DocumentID:    req.DocumentIDs[0],
		Stage:         "parsing",
		Message:       "RAGFlow 已受理文档解析请求",
		Percent:       &pct,
		TotalUnits:    len(req.DocumentIDs),
		Timestamp:     p.nowUTC().Format(time.RFC3339),
	}); err != nil {
		return kp.IngestJobReceipt{}, err
	}
	return kp.IngestJobReceipt{
		Status:        kp.StatusRunning,
		ExternalJobID: jobID,
		DatasetRef:    req.DatasetRef,
		DocumentID:    req.DocumentIDs[0],
		TotalUnits:    len(req.DocumentIDs),
		StartedAt:     p.nowUTC().Format(time.RFC3339),
		Retryable:     false,
	}, nil
}

func (p *ragflowProvider) GetIngestJob(ctx context.Context, req kp.GetIngestJobRequest) (kp.IngestJobReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.IngestJobReceipt{}, err
	}
	datasetRef, docID := parseRAGFlowJobID(req.DatasetRef, req.ExternalJobID)
	if !safeIDRe.MatchString(datasetRef) || !safeIDRe.MatchString(docID) {
		return kp.IngestJobReceipt{}, kp.NewProviderError(kp.CodeInvalidInput, "cannot resolve datasetRef and documentId from externalJobId")
	}
	item, err := fetchRAGFlowDocument(ctx, c, datasetRef, docID)
	if err != nil {
		return kp.IngestJobReceipt{}, err
	}
	ps := mapRAGFlowParseStatus(item["run"])
	status := mapParseToJobStatus(ps)
	progressFloat, _ := parseFloat(item["progress"])
	processed := nonNegInt(item["chunk_count"])
	total := processed
	if progressFloat > 0 && progressFloat < 1 && processed > 0 {
		total = max(processed, int(math.Round(float64(processed)/progressFloat)))
	}
	receipt := kp.IngestJobReceipt{
		Status:         status,
		ExternalJobID:  req.ExternalJobID,
		DatasetRef:     datasetRef,
		DocumentID:     docID,
		Version:        sanitizeSingleLine(str(item["version"]), 128),
		ProcessedUnits: processed,
		TotalUnits:     total,
		StartedAt:      parseTimestampRFC3339(item["process_begin_at"]),
		Retryable:      false,
	}
	if status == kp.StatusSucceeded {
		receipt.FinishedAt = parseTimestampRFC3339(item["update_time"])
	}
	if status == kp.StatusFailed {
		receipt.ErrorCode = kp.CodePluginError
		receipt.ErrorSummary = c.redact(str(item["progress_msg"]))
		if receipt.ErrorSummary == "" {
			receipt.ErrorSummary = "RAGFlow document parse failed"
		}
	}
	return receipt, nil
}

func (p *ragflowProvider) UpdateChunk(ctx context.Context, req kp.UpdateChunkRequest) (kp.ChunkMutationReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.ChunkMutationReceipt{}, err
	}
	payload := object{}
	if req.Text != "" {
		payload["content"] = req.Text
	}
	if len(req.Keywords) > 0 {
		payload["important_keywords"] = req.Keywords
	}
	if len(req.Questions) > 0 {
		payload["questions"] = req.Questions
	}
	if req.Enabled != nil {
		payload["available"] = *req.Enabled
	}
	if len(payload) == 0 {
		return kp.ChunkMutationReceipt{}, kp.NewProviderError(kp.CodeInvalidInput, "update_chunk requires at least one modified field")
	}
	route := "/datasets/" + url.PathEscape(req.DatasetRef) + "/documents/" + url.PathEscape(req.DocumentID) + "/chunks/" + url.PathEscape(req.ChunkID)
	doc, outcome, err := c.doJSON(ctx, http.MethodPut, route, nil, payload)
	if err != nil {
		return kp.ChunkMutationReceipt{}, err
	}
	if doc == nil {
		inv := &kp.InvestigationReceipt{
			OperationID:    req.OperationID,
			IdempotencyKey: req.IdempotencyKey,
			DatasetRef:     req.DatasetRef,
			DocumentID:     req.DocumentID,
			HTTPStatus:     outcome.httpStatus,
			Summary:        outcome.summary,
			CheckedAt:      p.nowUTC().Format(time.RFC3339),
		}
		if outcome.rejected {
			inv.Outcome = "rejected"
			return kp.ChunkMutationReceipt{
				Status:        kp.StatusFailed,
				ChunkID:       req.ChunkID,
				ErrorCode:     outcome.errCode,
				ErrorSummary:  outcome.summary,
				Retryable:     false,
				Investigation: inv,
			}, nil
		}
		inv.Outcome = "unknown"
		return kp.ChunkMutationReceipt{
			Status:        kp.StatusUnknown,
			ChunkID:       req.ChunkID,
			ErrorCode:     outcome.errCode,
			ErrorSummary:  outcome.summary,
			Retryable:     false,
			Investigation: inv,
		}, nil
	}
	return kp.ChunkMutationReceipt{
		Status:    kp.StatusSucceeded,
		ChunkID:   req.ChunkID,
		Version:   sanitizeSingleLine(str(obj(doc["data"])["version"]), 128),
		Retryable: false,
	}, nil
}

func (p *ragflowProvider) DeleteDocument(ctx context.Context, req kp.DeleteDocumentRequest) (kp.DeleteReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.DeleteReceipt{}, err
	}
	route := "/datasets/" + url.PathEscape(req.DatasetRef) + "/documents"
	doc, outcome, err := c.doJSON(ctx, http.MethodDelete, route, nil, object{"ids": []string{req.DocumentID}})
	if err != nil {
		return kp.DeleteReceipt{}, err
	}
	if doc == nil {
		inv := &kp.InvestigationReceipt{
			OperationID:    req.OperationID,
			IdempotencyKey: req.IdempotencyKey,
			DatasetRef:     req.DatasetRef,
			DocumentID:     req.DocumentID,
			HTTPStatus:     outcome.httpStatus,
			Summary:        outcome.summary,
			CheckedAt:      p.nowUTC().Format(time.RFC3339),
		}
		if outcome.rejected {
			inv.Outcome = "rejected"
			return kp.DeleteReceipt{
				Status:        kp.StatusFailed,
				Deleted:       false,
				DocumentID:    req.DocumentID,
				ErrorCode:     outcome.errCode,
				ErrorSummary:  outcome.summary,
				Retryable:     false,
				Investigation: inv,
			}, nil
		}
		inv.Outcome = "unknown"
		return kp.DeleteReceipt{
			Status:        kp.StatusUnknown,
			Deleted:       false,
			DocumentID:    req.DocumentID,
			ErrorCode:     outcome.errCode,
			ErrorSummary:  outcome.summary,
			Retryable:     false,
			Investigation: inv,
		}, nil
	}
	return kp.DeleteReceipt{
		Status:     kp.StatusSucceeded,
		Deleted:    true,
		DocumentID: req.DocumentID,
		Retryable:  false,
	}, nil
}

func emitProgressEvent(ctx context.Context, ev kp.ProgressEvent) error {
	rep := kp.ProgressFromContext(ctx)
	if rep == nil {
		return nil
	}
	if err := rep.Emit(ctx, ev); err != nil {
		if errors.Is(err, kp.ErrSecretLeak) {
			return err
		}
	}
	return nil
}

func (p *ragflowProvider) datasetMutationFailure(opID, idemKey string, outcome httpOutcome) kp.DatasetMutationReceipt {
	inv := &kp.InvestigationReceipt{
		OperationID:    opID,
		IdempotencyKey: idemKey,
		HTTPStatus:     outcome.httpStatus,
		Summary:        outcome.summary,
		CheckedAt:      p.nowUTC().Format(time.RFC3339),
	}
	if outcome.rejected {
		inv.Outcome = "rejected"
		return kp.DatasetMutationReceipt{
			Status:        kp.StatusFailed,
			ErrorCode:     outcome.errCode,
			ErrorSummary:  outcome.summary,
			Retryable:     false,
			Investigation: inv,
		}
	}
	inv.Outcome = "unknown"
	return kp.DatasetMutationReceipt{
		Status:        kp.StatusUnknown,
		ErrorCode:     outcome.errCode,
		ErrorSummary:  outcome.summary,
		Retryable:     false,
		Investigation: inv,
	}
}

func (p *ragflowProvider) datasetMutationUnknown(opID, idemKey string, status int, msg string) kp.DatasetMutationReceipt {
	return kp.DatasetMutationReceipt{
		Status:       kp.StatusUnknown,
		ErrorCode:    kp.CodeUnavailable,
		ErrorSummary: msg,
		Retryable:    false,
		Investigation: &kp.InvestigationReceipt{
			OperationID:    opID,
			IdempotencyKey: idemKey,
			HTTPStatus:     status,
			Outcome:        "unknown",
			Summary:        msg,
			CheckedAt:      p.nowUTC().Format(time.RFC3339),
		},
	}
}

func (p *ragflowProvider) ingestJobFailure(opID, idemKey, datasetRef, docID string, outcome httpOutcome) kp.IngestJobReceipt {
	inv := &kp.InvestigationReceipt{
		OperationID:    opID,
		IdempotencyKey: idemKey,
		DatasetRef:     datasetRef,
		DocumentID:     docID,
		HTTPStatus:     outcome.httpStatus,
		Summary:        outcome.summary,
		CheckedAt:      p.nowUTC().Format(time.RFC3339),
	}
	if outcome.rejected {
		inv.Outcome = "rejected"
		return kp.IngestJobReceipt{
			Status:        kp.StatusFailed,
			DatasetRef:    datasetRef,
			DocumentID:    docID,
			ErrorCode:     outcome.errCode,
			ErrorSummary:  outcome.summary,
			Retryable:     false,
			Investigation: inv,
		}
	}
	inv.Outcome = "unknown"
	return kp.IngestJobReceipt{
		Status:        kp.StatusUnknown,
		DatasetRef:    datasetRef,
		DocumentID:    docID,
		ErrorCode:     outcome.errCode,
		ErrorSummary:  outcome.summary,
		Retryable:     false,
		Investigation: inv,
	}
}

func (p *ragflowProvider) ingestJobUnknown(opID, idemKey, datasetRef, docID string, status int, msg string) kp.IngestJobReceipt {
	return kp.IngestJobReceipt{
		Status:       kp.StatusUnknown,
		DatasetRef:   datasetRef,
		DocumentID:   docID,
		ErrorCode:    kp.CodeUnavailable,
		ErrorSummary: msg,
		Retryable:    false,
		Investigation: &kp.InvestigationReceipt{
			OperationID:    opID,
			IdempotencyKey: idemKey,
			DatasetRef:     datasetRef,
			DocumentID:     docID,
			HTTPStatus:     status,
			Outcome:        "unknown",
			Summary:        msg,
			CheckedAt:      p.nowUTC().Format(time.RFC3339),
		},
	}
}

func extractUploadedRAGFlowDoc(data any) (string, kp.JobStatus) {
	if arr, ok := data.([]any); ok && len(arr) > 0 {
		first := obj(arr[0])
		if first != nil {
			id := sanitizeSingleLine(str(first["id"]), 128)
			if mapRAGFlowParseStatus(first["run"]) == kp.ParseStatusReady {
				return id, kp.StatusSucceeded
			}
			return id, kp.StatusQueued
		}
	}
	if m := obj(data); m != nil {
		id := sanitizeSingleLine(str(m["id"]), 128)
		return id, kp.StatusQueued
	}
	return "", kp.StatusUnknown
}

func parseRAGFlowJobID(defaultDatasetRef, externalJobID string) (string, string) {
	parts := strings.Split(strings.TrimSpace(externalJobID), ":")
	if len(parts) == 3 && (parts[0] == "doc" || parts[0] == "parse") {
		ds := parts[1]
		if ds == "" {
			ds = defaultDatasetRef
		}
		return ds, parts[2]
	}
	return strings.TrimSpace(defaultDatasetRef), strings.TrimSpace(externalJobID)
}

func mapParseToJobStatus(ps kp.ParseStatus) kp.JobStatus {
	switch ps {
	case kp.ParseStatusPending:
		return kp.StatusQueued
	case kp.ParseStatusParsing:
		return kp.StatusRunning
	case kp.ParseStatusReady:
		return kp.StatusSucceeded
	case kp.ParseStatusFailed:
		return kp.StatusFailed
	case kp.ParseStatusStale:
		return kp.StatusCanceled
	default:
		return kp.StatusUnknown
	}
}

func safeUploadFilename(title, mimeType string) string {
	clean := sanitizeSingleLine(title, 96)
	clean = strings.NewReplacer("/", "_", "\\", "_", "..", "_", ":", "_").Replace(clean)
	if clean == "" {
		clean = "document"
	}
	if strings.Contains(clean, ".") {
		return clean
	}
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "text/markdown":
		return clean + ".md"
	case "application/json":
		return clean + ".json"
	default:
		return clean + ".txt"
	}
}
