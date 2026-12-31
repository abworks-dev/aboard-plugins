package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
)

func (p *difyKnowledgeProvider) ListChunks(ctx context.Context, req kp.ListChunksRequest) (kp.ListChunksResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.ListChunksResult{}, err
	}
	q := url.Values{}
	if kw := sanitizeSingleLine(req.Query, kp.MaxChunkQueryBytes); kw != "" {
		q.Set("keyword", kw)
	}
	route := "/datasets/" + url.PathEscape(req.DatasetRef) + "/documents/" + url.PathEscape(req.DocumentID) + "/segments"
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, route, q, nil)
	if err != nil {
		return kp.ListChunksResult{}, err
	}
	if doc == nil {
		return kp.ListChunksResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rows, ok := doc["data"].([]any)
	if !ok {
		return kp.ListChunksResult{}, kp.NewProviderError(kp.CodeUnavailable, "Dify list_chunks missing data array")
	}
	limit := req.Limit
	if limit <= 0 || limit > kp.MaxChunksPerPage {
		limit = kp.MaxChunksPerPage
	}
	chunks := make([]kp.ChunkItem, 0, min(len(rows), limit))
	for i, raw := range rows {
		if len(chunks) >= limit {
			break
		}
		item := obj(raw)
		cid := sanitizeSingleLine(str(item["id"]), 128)
		text := sanitizeMultiline(str(item["content"]), kp.MaxChunkTextBytes)
		if !safeIDRe.MatchString(cid) || text == "" {
			continue
		}
		var enabled *bool
		if b, ok := item["enabled"].(bool); ok {
			enabled = &b
		}
		chunks = append(chunks, kp.ChunkItem{
			ChunkID:    cid,
			DocumentID: req.DocumentID,
			Position:   max(nonNegInt(item["position"]), i),
			Text:       text,
			Enabled:    enabled,
			Version:    sanitizeSingleLine(str(item["index_node_hash"]), 128),
			Keywords:   cleanUniqueStrings(item["keywords"], kp.MaxKeywords, 64),
			Location:   &kp.HitLocation{Kind: kp.LocationExternalChunk},
		})
	}
	return kp.ListChunksResult{Chunks: chunks}, nil
}

func (p *difyKnowledgeProvider) Retrieve(ctx context.Context, req kp.RetrieveRequest) (kp.RetrieveResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.RetrieveResult{}, err
	}
	datasetRef := strings.TrimSpace(req.DatasetRef)
	if datasetRef == "" {
		datasetRef = c.defaultDatasetID
	}
	if datasetRef == "" {
		return kp.RetrieveResult{}, kp.NewProviderError(kp.CodeInvalidInput, "Dify retrieve requires datasetRef or defaultDatasetId")
	}
	model := object{
		"search_method": "hybrid_search",
		"top_k":         req.TopK,
	}
	reranked := false
	if req.MinimumScore != nil {
		model["score_threshold_enabled"] = true
		model["score_threshold"] = *req.MinimumScore
	}
	if len(req.Params) > 0 {
		var params struct {
			SearchMethod    string   `json:"searchMethod,omitempty"`
			RerankingEnable *bool    `json:"rerankingEnable,omitempty"`
			ScoreThreshold  *float64 `json:"scoreThreshold,omitempty"`
		}
		if kp.DecodeStrictWithLimit(req.Params, &params, kp.MaxConfigBytes) != nil {
			return kp.RetrieveResult{}, kp.NewProviderError(kp.CodeInvalidInput, "invalid Dify retrieval params")
		}
		if params.SearchMethod != "" {
			model["search_method"] = params.SearchMethod
		}
		if params.RerankingEnable != nil {
			model["reranking_enable"] = *params.RerankingEnable
			reranked = *params.RerankingEnable
		}
		if params.ScoreThreshold != nil && req.MinimumScore == nil {
			model["score_threshold_enabled"] = true
			model["score_threshold"] = *params.ScoreThreshold
		}
	}

	started := p.nowUTC()
	route := "/datasets/" + url.PathEscape(datasetRef) + "/retrieve"
	doc, outcome, err := c.doJSON(ctx, http.MethodPost, route, nil, object{
		"query":           req.Query,
		"retrieval_model": model,
	})
	if err != nil {
		return kp.RetrieveResult{}, err
	}
	if doc == nil {
		return kp.RetrieveResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	records, _ := doc["records"].([]any)
	hits := make([]kp.RetrievalHit, 0, min(len(records), req.TopK))
	docSet := make(map[string]struct{})
	for _, raw := range records {
		if len(hits) >= req.TopK || len(hits) >= kp.MaxHitsPerRetrieve {
			break
		}
		rec := obj(raw)
		seg := obj(rec["segment"])
		docObj := obj(seg["document"])
		segID := sanitizeSingleLine(str(seg["id"]), 128)
		docID := sanitizeSingleLine(str(seg["document_id"]), 128)
		if docID == "" {
			docID = sanitizeSingleLine(str(docObj["id"]), 128)
		}
		snippet := sanitizeMultiline(str(seg["content"]), kp.MaxSnippetBytes)
		if !safeIDRe.MatchString(docID) || !safeIDRe.MatchString(segID) || snippet == "" {
			continue
		}
		title := sanitizeSingleLine(str(docObj["name"]), 256)
		if title == "" {
			title = docID
		}
		score, _ := parseOptionalFloat(rec["score"])
		score = clampScore(score)
		if req.MinimumScore != nil && score < *req.MinimumScore {
			continue
		}
		docSet[docID] = struct{}{}
		srcVer := sanitizeSingleLine(str(docObj["batch"]), 128)
		digest := sanitizeSingleLine(str(seg["index_node_hash"]), 128)
		meta := map[string]string{}
		if digest != "" {
			meta["contentDigest"] = digest
		}
		trust := kp.CitationTrustUnverifiedClue
		if srcVer != "" && digest != "" {
			trust = kp.CitationTrustSnapshotVerifiable
		}
		hits = append(hits, kp.RetrievalHit{
			Rank:          len(hits),
			DatasetRef:    datasetRef,
			DocumentID:    docID,
			ChunkID:       segID,
			Title:         title,
			Snippet:       snippet,
			Score:         score,
			CitationTrust: trust,
			SourceVersion: srcVer,
			Location:      &kp.HitLocation{Kind: kp.LocationExternalChunk},
			Metadata:      cleanMeta(meta),
		})
	}
	return kp.RetrieveResult{
		ProviderType: "dify",
		DatasetRef:   datasetRef,
		Hits:         hits,
		Truncated:    len(records) > len(hits),
		Metrics: &kp.RetrieveMetrics{
			DurationMS:   max(p.nowUTC().Sub(started).Milliseconds(), 0),
			SearchedDocs: len(docSet),
			Reranked:     reranked,
		},
	}, nil
}

func (p *difyKnowledgeProvider) CreateDataset(ctx context.Context, req kp.CreateDatasetRequest) (kp.DatasetMutationReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.DatasetMutationReceipt{}, err
	}
	payload := object{"name": req.Name, "indexing_technique": "high_quality", "permission": "only_me"}
	if req.Description != "" {
		payload["description"] = req.Description
	}
	doc, outcome, err := c.doJSON(ctx, http.MethodPost, "/datasets", nil, payload)
	if err != nil {
		return kp.DatasetMutationReceipt{}, err
	}
	if doc == nil {
		inv := &kp.InvestigationReceipt{
			OperationID:    req.OperationID,
			IdempotencyKey: req.IdempotencyKey,
			HTTPStatus:     outcome.httpStatus,
			Summary:        outcome.summary,
			CheckedAt:      p.nowUTC().Format(time.RFC3339),
		}
		if outcome.rejected {
			inv.Outcome = "rejected"
			return kp.DatasetMutationReceipt{Status: kp.StatusFailed, ErrorCode: outcome.errCode, ErrorSummary: outcome.summary, Retryable: false, Investigation: inv}, nil
		}
		inv.Outcome = "unknown"
		return kp.DatasetMutationReceipt{Status: kp.StatusUnknown, ErrorCode: outcome.errCode, ErrorSummary: outcome.summary, Retryable: false, Investigation: inv}, nil
	}
	id := sanitizeSingleLine(str(doc["id"]), 128)
	if !safeIDRe.MatchString(id) {
		return kp.DatasetMutationReceipt{
			Status:       kp.StatusUnknown,
			ErrorCode:    kp.CodeUnavailable,
			ErrorSummary: "Dify create_dataset returned missing id",
			Retryable:    false,
			Investigation: &kp.InvestigationReceipt{
				OperationID: req.OperationID, IdempotencyKey: req.IdempotencyKey,
				HTTPStatus: outcome.httpStatus, Outcome: "unknown",
				Summary: "Dify create_dataset returned missing id", CheckedAt: p.nowUTC().Format(time.RFC3339),
			},
		}, nil
	}
	return kp.DatasetMutationReceipt{Status: kp.StatusSucceeded, DatasetRef: id, Name: req.Name, Retryable: false}, nil
}

func (p *difyKnowledgeProvider) IngestDocument(ctx context.Context, req kp.IngestDocumentRequest) (kp.IngestJobReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.IngestJobReceipt{}, err
	}
	text := req.InlineText
	if text == "" {
		text = "contentRef:" + req.ContentRef
	}
	if err := emitKBProgress(ctx, kp.ProgressEvent{
		Type: "ingest_started", Status: kp.StatusRunning, DatasetRef: req.DatasetRef,
		Stage: "create_by_text", Message: "开始向 Dify 知识库提交文档", Timestamp: p.nowUTC().Format(time.RFC3339),
	}); err != nil {
		return kp.IngestJobReceipt{}, err
	}
	payload := object{
		"name":               req.Title,
		"text":               text,
		"indexing_technique": "high_quality",
		"process_rule":       object{"mode": "automatic"},
	}
	route := "/datasets/" + url.PathEscape(req.DatasetRef) + "/document/create-by-text"
	doc, outcome, err := c.doJSON(ctx, http.MethodPost, route, nil, payload)
	if err != nil {
		return kp.IngestJobReceipt{}, err
	}
	if doc == nil {
		return p.kbIngestFailure(req.OperationID, req.IdempotencyKey, req.DatasetRef, "", outcome), nil
	}
	docObj := obj(doc["document"])
	docID := sanitizeSingleLine(str(docObj["id"]), 128)
	batch := sanitizeSingleLine(str(doc["batch"]), 128)
	if !safeIDRe.MatchString(docID) {
		return kp.IngestJobReceipt{
			Status: kp.StatusUnknown, DatasetRef: req.DatasetRef, ErrorCode: kp.CodeUnavailable,
			ErrorSummary: "Dify ingest_document returned missing document id", Retryable: false,
			Investigation: &kp.InvestigationReceipt{
				OperationID: req.OperationID, IdempotencyKey: req.IdempotencyKey, DatasetRef: req.DatasetRef,
				HTTPStatus: outcome.httpStatus, Outcome: "unknown", Summary: "Dify ingest_document returned missing document id",
				CheckedAt: p.nowUTC().Format(time.RFC3339),
			},
		}, nil
	}
	jobID := "doc:" + req.DatasetRef + ":" + docID
	if safeIDRe.MatchString(batch) {
		jobID = "batch:" + req.DatasetRef + ":" + batch
	}
	pct := 50
	if err := emitKBProgress(ctx, kp.ProgressEvent{
		Type: "ingest_submitted", Status: kp.StatusRunning, ExternalJobID: jobID,
		DatasetRef: req.DatasetRef, DocumentID: docID, Stage: "indexing",
		Message: "Dify 已受理文档索引作业", Percent: &pct, Timestamp: p.nowUTC().Format(time.RFC3339),
	}); err != nil {
		return kp.IngestJobReceipt{}, err
	}
	return kp.IngestJobReceipt{
		Status: kp.StatusRunning, ExternalJobID: jobID, DatasetRef: req.DatasetRef,
		DocumentID: docID, Version: batch, StartedAt: p.nowUTC().Format(time.RFC3339), Retryable: false,
	}, nil
}

func (p *difyKnowledgeProvider) TriggerParse(ctx context.Context, req kp.TriggerParseRequest) (kp.IngestJobReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.IngestJobReceipt{}, err
	}
	if err := emitKBProgress(ctx, kp.ProgressEvent{
		Type: "parse_started", Status: kp.StatusQueued, DatasetRef: req.DatasetRef,
		DocumentID: req.DocumentIDs[0], Stage: "enable_index", Message: "触发 Dify 文档启用与重索引",
		Timestamp: p.nowUTC().Format(time.RFC3339),
	}); err != nil {
		return kp.IngestJobReceipt{}, err
	}
	route := "/datasets/" + url.PathEscape(req.DatasetRef) + "/documents/status/enable"
	doc, outcome, err := c.doJSON(ctx, http.MethodPatch, route, nil, object{"document_ids": req.DocumentIDs})
	if err != nil {
		return kp.IngestJobReceipt{}, err
	}
	if doc == nil {
		return p.kbIngestFailure(req.OperationID, req.IdempotencyKey, req.DatasetRef, req.DocumentIDs[0], outcome), nil
	}
	jobID := "doc:" + req.DatasetRef + ":" + req.DocumentIDs[0]
	pct := 100
	if err := emitKBProgress(ctx, kp.ProgressEvent{
		Type: "parse_triggered", Status: kp.StatusRunning, ExternalJobID: jobID,
		DatasetRef: req.DatasetRef, DocumentID: req.DocumentIDs[0], Stage: "indexing",
		Message: "Dify 文档解析已触发", Percent: &pct, TotalUnits: len(req.DocumentIDs),
		Timestamp: p.nowUTC().Format(time.RFC3339),
	}); err != nil {
		return kp.IngestJobReceipt{}, err
	}
	return kp.IngestJobReceipt{
		Status: kp.StatusRunning, ExternalJobID: jobID, DatasetRef: req.DatasetRef,
		DocumentID: req.DocumentIDs[0], TotalUnits: len(req.DocumentIDs),
		StartedAt: p.nowUTC().Format(time.RFC3339), Retryable: false,
	}, nil
}

func (p *difyKnowledgeProvider) GetIngestJob(ctx context.Context, req kp.GetIngestJobRequest) (kp.IngestJobReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.IngestJobReceipt{}, err
	}
	kind, ds, ref := parseDifyJobID(req.DatasetRef, req.ExternalJobID)
	if !safeIDRe.MatchString(ds) || !safeIDRe.MatchString(ref) {
		return kp.IngestJobReceipt{}, kp.NewProviderError(kp.CodeInvalidInput, "invalid Dify externalJobId")
	}
	if kind == "batch" {
		route := "/datasets/" + url.PathEscape(ds) + "/documents/" + url.PathEscape(ref) + "/indexing-status"
		doc, outcome, err := c.doJSON(ctx, http.MethodGet, route, nil, nil)
		if err != nil {
			return kp.IngestJobReceipt{}, err
		}
		if doc == nil {
			return kp.IngestJobReceipt{}, kp.NewProviderError(outcome.errCode, outcome.summary)
		}
		rows, _ := doc["data"].([]any)
		if len(rows) == 0 {
			return kp.IngestJobReceipt{Status: kp.StatusUnknown, ExternalJobID: req.ExternalJobID, DatasetRef: ds, Retryable: false}, nil
		}
		item := obj(rows[0])
		st := mapDifyJobStatus(str(item["indexing_status"]))
		receipt := kp.IngestJobReceipt{
			Status:         st,
			ExternalJobID:  req.ExternalJobID,
			DatasetRef:     ds,
			DocumentID:     sanitizeSingleLine(str(item["id"]), 128),
			ProcessedUnits: nonNegInt(item["completed_segments"]),
			TotalUnits:     nonNegInt(item["total_segments"]),
			Retryable:      false,
		}
		if st == kp.StatusFailed {
			receipt.ErrorCode = kp.CodePluginError
			receipt.ErrorSummary = c.egress.RedactText(str(item["error"]), kp.MaxErrorMsgBytes)
			if receipt.ErrorSummary == "" {
				receipt.ErrorSummary = "Dify indexing failed"
			}
		}
		return receipt, nil
	}
	detail, err := p.GetDocument(ctx, kp.GetDocumentRequest{
		WorkspaceID: req.WorkspaceID, OperationID: req.OperationID,
		Config: req.Config, Secrets: req.Secrets, ProxyURL: req.ProxyURL,
		DatasetRef: ds, DocumentID: ref,
	})
	if err != nil {
		return kp.IngestJobReceipt{}, err
	}
	st := mapParseStatusToJob(detail.ParseStatus)
	rec := kp.IngestJobReceipt{
		Status: st, ExternalJobID: req.ExternalJobID, DatasetRef: ds, DocumentID: ref,
		ProcessedUnits: detail.ChunkCount, TotalUnits: detail.ChunkCount, Retryable: false,
	}
	if st == kp.StatusFailed {
		rec.ErrorCode = kp.CodePluginError
		rec.ErrorSummary = detail.ParseMessage
		if rec.ErrorSummary == "" {
			rec.ErrorSummary = "Dify document parse failed"
		}
	}
	return rec, nil
}

func (p *difyKnowledgeProvider) UpdateChunk(ctx context.Context, req kp.UpdateChunkRequest) (kp.ChunkMutationReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.ChunkMutationReceipt{}, err
	}
	seg := object{}
	if req.Text != "" {
		seg["content"] = req.Text
	}
	if len(req.Keywords) > 0 {
		seg["keywords"] = req.Keywords
	}
	if req.Enabled != nil {
		seg["enabled"] = *req.Enabled
	}
	if len(seg) == 0 {
		return kp.ChunkMutationReceipt{}, kp.NewProviderError(kp.CodeInvalidInput, "update_chunk requires at least one change")
	}
	route := "/datasets/" + url.PathEscape(req.DatasetRef) + "/documents/" + url.PathEscape(req.DocumentID) + "/segments/" + url.PathEscape(req.ChunkID)
	doc, outcome, err := c.doJSON(ctx, http.MethodPost, route, nil, object{"segment": seg})
	if err != nil {
		return kp.ChunkMutationReceipt{}, err
	}
	if doc == nil {
		inv := &kp.InvestigationReceipt{
			OperationID: req.OperationID, IdempotencyKey: req.IdempotencyKey,
			DatasetRef: req.DatasetRef, DocumentID: req.DocumentID,
			HTTPStatus: outcome.httpStatus, Summary: outcome.summary, CheckedAt: p.nowUTC().Format(time.RFC3339),
		}
		if outcome.rejected {
			inv.Outcome = "rejected"
			return kp.ChunkMutationReceipt{Status: kp.StatusFailed, ChunkID: req.ChunkID, ErrorCode: outcome.errCode, ErrorSummary: outcome.summary, Retryable: false, Investigation: inv}, nil
		}
		inv.Outcome = "unknown"
		return kp.ChunkMutationReceipt{Status: kp.StatusUnknown, ChunkID: req.ChunkID, ErrorCode: outcome.errCode, ErrorSummary: outcome.summary, Retryable: false, Investigation: inv}, nil
	}
	return kp.ChunkMutationReceipt{Status: kp.StatusSucceeded, ChunkID: req.ChunkID, Version: sanitizeSingleLine(str(obj(doc["data"])["index_node_hash"]), 128), Retryable: false}, nil
}

func (p *difyKnowledgeProvider) DeleteDocument(ctx context.Context, req kp.DeleteDocumentRequest) (kp.DeleteReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.DeleteReceipt{}, err
	}
	route := "/datasets/" + url.PathEscape(req.DatasetRef) + "/documents/" + url.PathEscape(req.DocumentID)
	doc, outcome, err := c.doJSON(ctx, http.MethodDelete, route, nil, nil)
	if err != nil {
		return kp.DeleteReceipt{}, err
	}
	if doc == nil {
		inv := &kp.InvestigationReceipt{
			OperationID: req.OperationID, IdempotencyKey: req.IdempotencyKey,
			DatasetRef: req.DatasetRef, DocumentID: req.DocumentID,
			HTTPStatus: outcome.httpStatus, Summary: outcome.summary, CheckedAt: p.nowUTC().Format(time.RFC3339),
		}
		if outcome.rejected {
			inv.Outcome = "rejected"
			return kp.DeleteReceipt{Status: kp.StatusFailed, Deleted: false, DocumentID: req.DocumentID, ErrorCode: outcome.errCode, ErrorSummary: outcome.summary, Retryable: false, Investigation: inv}, nil
		}
		inv.Outcome = "unknown"
		return kp.DeleteReceipt{Status: kp.StatusUnknown, Deleted: false, DocumentID: req.DocumentID, ErrorCode: outcome.errCode, ErrorSummary: outcome.summary, Retryable: false, Investigation: inv}, nil
	}
	return kp.DeleteReceipt{Status: kp.StatusSucceeded, Deleted: true, DocumentID: req.DocumentID, Retryable: false}, nil
}

func (p *difyKnowledgeProvider) ExportPipelineDSL(ctx context.Context, req kp.ExportPipelineDSLRequest) (kp.PipelineDSLExport, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.PipelineDSLExport{}, err
	}
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/datasets/"+url.PathEscape(req.DatasetRef), nil, nil)
	if err != nil {
		return kp.PipelineDSLExport{}, err
	}
	if doc == nil {
		return kp.PipelineDSLExport{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	dslDoc := object{
		"name":              sanitizeSingleLine(str(doc["name"]), 128),
		"sourceVendor":      "dify",
		"datasetRef":        req.DatasetRef,
		"indexingTechnique": sanitizeSingleLine(str(doc["indexing_technique"]), 64),
		"embeddingModel":    sanitizeSingleLine(str(doc["embedding_model"]), 128),
		"retrievalModel":    c.egress.ScrubValue(doc["retrieval_model_dict"]),
		"steps": []object{
			{"id": "split", "kind": "text_splitter", "config": object{"docForm": sanitizeSingleLine(str(doc["doc_form"]), 64)}},
			{"id": "index", "kind": "semantic_index", "config": object{"indexingTechnique": sanitizeSingleLine(str(doc["indexing_technique"]), 64)}},
			{"id": "retrieve", "kind": "hybrid_retrieval", "config": object{"topK": 5}},
		},
	}
	raw, err := json.Marshal(dslDoc)
	if err != nil || len(raw) > kp.MaxPipelineDSLBytes {
		return kp.PipelineDSLExport{}, kp.NewProviderError(kp.CodeUnavailable, "cannot encode Dify knowledge DSL")
	}
	return kp.PipelineDSLExport{
		SourceVendor: "dify", DatasetRef: req.DatasetRef, DSLVersion: "dify-kb-v1",
		DSLJSON: string(raw), CredentialsStripped: true,
	}, nil
}

func (p *difyKnowledgeProvider) kbIngestFailure(opID, idemKey, ds, docID string, outcome kbOutcome) kp.IngestJobReceipt {
	inv := &kp.InvestigationReceipt{
		OperationID: opID, IdempotencyKey: idemKey, DatasetRef: ds, DocumentID: docID,
		HTTPStatus: outcome.httpStatus, Summary: outcome.summary, CheckedAt: p.nowUTC().Format(time.RFC3339),
	}
	if outcome.rejected {
		inv.Outcome = "rejected"
		return kp.IngestJobReceipt{Status: kp.StatusFailed, DatasetRef: ds, DocumentID: docID, ErrorCode: outcome.errCode, ErrorSummary: outcome.summary, Retryable: false, Investigation: inv}
	}
	inv.Outcome = "unknown"
	return kp.IngestJobReceipt{Status: kp.StatusUnknown, DatasetRef: ds, DocumentID: docID, ErrorCode: outcome.errCode, ErrorSummary: outcome.summary, Retryable: false, Investigation: inv}
}

func emitKBProgress(ctx context.Context, ev kp.ProgressEvent) error {
	rep := kp.ProgressFromContext(ctx)
	if rep == nil {
		return nil
	}
	if err := rep.Emit(ctx, ev); err != nil && errors.Is(err, kp.ErrSecretLeak) {
		return err
	}
	return nil
}

func mapDifyIndexingStatus(s string) kp.ParseStatus {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "waiting", "queuing":
		return kp.ParseStatusPending
	case "parsing", "cleaning", "splitting", "indexing":
		return kp.ParseStatusParsing
	case "completed":
		return kp.ParseStatusReady
	case "error":
		return kp.ParseStatusFailed
	case "paused":
		return kp.ParseStatusStale
	default:
		return kp.ParseStatusUnsupported
	}
}

func mapDifyJobStatus(s string) kp.JobStatus {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "waiting", "queuing":
		return kp.StatusQueued
	case "parsing", "cleaning", "splitting", "indexing":
		return kp.StatusRunning
	case "completed":
		return kp.StatusSucceeded
	case "error":
		return kp.StatusFailed
	case "paused":
		return kp.StatusCanceled
	default:
		return kp.StatusUnknown
	}
}

func mapParseStatusToJob(ps kp.ParseStatus) kp.JobStatus {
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

func parseDifyJobID(defaultDS, jobID string) (string, string, string) {
	parts := strings.Split(strings.TrimSpace(jobID), ":")
	if len(parts) == 3 && (parts[0] == "batch" || parts[0] == "doc") {
		ds := parts[1]
		if ds == "" {
			ds = defaultDS
		}
		return parts[0], ds, parts[2]
	}
	return "doc", strings.TrimSpace(defaultDS), strings.TrimSpace(jobID)
}

func cleanUniqueStrings(v any, maxItems, maxBytes int) []string {
	raw, ok := v.([]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(raw), maxItems))
	seen := make(map[string]struct{}, len(raw))
	for _, elem := range raw {
		if len(out) >= maxItems {
			break
		}
		s := sanitizeSingleLine(str(elem), maxBytes)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cleanMeta(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if metaKeyRe.MatchString(k) && v != "" {
			out[k] = sanitizeSingleLine(v, kp.MaxMetadataValueBytes)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
