package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
)

func (p *ragflowProvider) TestConnection(ctx context.Context, req kp.TestConnectionRequest) (kp.TestConnectionResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.TestConnectionResult{}, err
	}
	started := p.nowUTC()
	q := url.Values{"page": {"1"}, "page_size": {"1"}}
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/datasets", q, nil)
	if err != nil {
		return kp.TestConnectionResult{}, err
	}
	latency := max(p.nowUTC().Sub(started).Milliseconds(), 0)
	if doc == nil {
		return kp.TestConnectionResult{
			OK:           false,
			LatencyMS:    latency,
			ErrorCode:    outcome.errCode,
			ErrorSummary: outcome.summary,
			Retryable:    outcome.ambiguous && !outcome.rejected,
		}, nil
	}
	count := 0
	if rows, ok := doc["data"].([]any); ok {
		count = len(rows)
	}
	return kp.TestConnectionResult{
		OK:            true,
		Summary:       sanitizeSingleLine(fmt.Sprintf("已连接到 RAGFlow 知识库服务（首屏探测到 %d 个数据集）", count), kp.MaxSummaryBytes),
		ServerVersion: sanitizeSingleLine(str(doc["version"]), 128),
		LatencyMS:     latency,
		AccountLabel:  c.egress.BaseURL().Host,
	}, nil
}

func (p *ragflowProvider) ListDatasets(ctx context.Context, req kp.ListDatasetsRequest) (kp.ListDatasetsResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.ListDatasetsResult{}, err
	}
	page, err := decodePageCursor(req.Cursor)
	if err != nil {
		return kp.ListDatasetsResult{}, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultPageLimit
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}
	q := url.Values{
		"page":      {strconv.Itoa(page)},
		"page_size": {strconv.Itoa(limit)},
	}
	var chunkMethodFilter string
	for k, v := range req.Filters {
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		switch k {
		case "query", "name":
			q.Set("name", sanitizeSingleLine(val, 256))
		case "chunkMethod":
			chunkMethodFilter = strings.ToLower(val)
		default:
			return kp.ListDatasetsResult{}, kp.NewProviderError(kp.CodeInvalidInput, "unsupported RAGFlow list_datasets filter")
		}
	}

	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/datasets", q, nil)
	if err != nil {
		return kp.ListDatasetsResult{}, err
	}
	if doc == nil {
		return kp.ListDatasetsResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rows, ok := doc["data"].([]any)
	if !ok {
		return kp.ListDatasetsResult{}, kp.NewProviderError(kp.CodeUnavailable, "RAGFlow list_datasets returned non-array data")
	}
	datasets := make([]kp.DatasetSummary, 0, len(rows))
	for _, raw := range rows {
		item := obj(raw)
		id := sanitizeSingleLine(str(item["id"]), 128)
		name := sanitizeSingleLine(str(item["name"]), 256)
		if !safeIDRe.MatchString(id) || name == "" {
			continue
		}
		cm := sanitizeSingleLine(str(item["chunk_method"]), 64)
		if chunkMethodFilter != "" && strings.ToLower(cm) != chunkMethodFilter {
			continue
		}
		datasets = append(datasets, kp.DatasetSummary{
			DatasetRef:     id,
			Name:           name,
			Description:    sanitizeSingleLine(str(item["description"]), kp.MaxDescriptionBytes),
			Profile:        cm,
			EmbeddingModel: sanitizeSingleLine(str(item["embedding_model"]), 256),
			DocumentCount:  nonNegInt(item["document_count"]),
			ChunkCount:     nonNegInt(item["chunk_count"]),
			UpdatedAt:      parseTimestampRFC3339(item["update_time"]),
		})
	}
	var nextCursor string
	if len(rows) >= limit {
		nextCursor = encodePageCursor(page + 1)
	}
	var totalPtr *int
	if t, ok := parseOptionalInt(doc["total"]); ok && t >= 0 {
		totalPtr = &t
	}
	return kp.ListDatasetsResult{
		Datasets:   datasets,
		NextCursor: nextCursor,
		Total:      totalPtr,
	}, nil
}

func (p *ragflowProvider) GetDataset(ctx context.Context, req kp.GetDatasetRequest) (kp.DatasetDetail, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.DatasetDetail{}, err
	}
	item, err := fetchRAGFlowDataset(ctx, c, req.DatasetRef)
	if err != nil {
		return kp.DatasetDetail{}, err
	}
	meta := map[string]string{}
	if perm := sanitizeSingleLine(str(item["permission"]), 64); perm != "" {
		meta["permission"] = perm
	}
	if lang := sanitizeSingleLine(str(item["language"]), 64); lang != "" {
		meta["language"] = lang
	}
	return kp.DatasetDetail{
		DatasetRef:     req.DatasetRef,
		Name:           sanitizeSingleLine(str(item["name"]), 256),
		Description:    sanitizeSingleLine(str(item["description"]), kp.MaxDescriptionBytes),
		Profile:        sanitizeSingleLine(str(item["chunk_method"]), 128),
		EmbeddingModel: sanitizeSingleLine(str(item["embedding_model"]), 256),
		ChunkMethod:    sanitizeSingleLine(str(item["chunk_method"]), 128),
		DocumentCount:  nonNegInt(item["document_count"]),
		ChunkCount:     nonNegInt(item["chunk_count"]),
		UpdatedAt:      parseTimestampRFC3339(item["update_time"]),
		Metadata:       nonEmptyMeta(meta),
	}, nil
}

func fetchRAGFlowDataset(ctx context.Context, c *ragflowClient, datasetRef string) (object, error) {
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/datasets", url.Values{"id": {datasetRef}}, nil)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rows, ok := doc["data"].([]any)
	if !ok || len(rows) == 0 {
		return nil, kp.NewProviderError(kp.CodeNotFound, "RAGFlow dataset not found")
	}
	item := obj(rows[0])
	if item == nil || str(item["id"]) != datasetRef || sanitizeSingleLine(str(item["name"]), 256) == "" {
		return nil, kp.NewProviderError(kp.CodeNotFound, "RAGFlow dataset not found")
	}
	return item, nil
}

func (p *ragflowProvider) ListDocuments(ctx context.Context, req kp.ListDocumentsRequest) (kp.ListDocumentsResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.ListDocumentsResult{}, err
	}
	page, err := decodePageCursor(req.Cursor)
	if err != nil {
		return kp.ListDocumentsResult{}, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultPageLimit
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}
	q := url.Values{
		"page":      {strconv.Itoa(page)},
		"page_size": {strconv.Itoa(limit)},
	}
	var statusFilter kp.ParseStatus
	for k, v := range req.Filters {
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		switch k {
		case "query", "keywords":
			q.Set("keywords", sanitizeSingleLine(val, 256))
		case "parseStatus":
			statusFilter = kp.ParseStatus(strings.ToLower(val))
		default:
			return kp.ListDocumentsResult{}, kp.NewProviderError(kp.CodeInvalidInput, "unsupported RAGFlow list_documents filter")
		}
	}

	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/datasets/"+url.PathEscape(req.DatasetRef)+"/documents", q, nil)
	if err != nil {
		return kp.ListDocumentsResult{}, err
	}
	if doc == nil {
		return kp.ListDocumentsResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	data := obj(doc["data"])
	rawDocs, _ := data["docs"].([]any)
	if rawDocs == nil {
		rawDocs, _ = doc["data"].([]any)
	}
	docs := make([]kp.DocumentSummary, 0, len(rawDocs))
	for _, raw := range rawDocs {
		item := obj(raw)
		id := sanitizeSingleLine(str(item["id"]), 128)
		title := sanitizeSingleLine(str(item["name"]), 256)
		if !safeIDRe.MatchString(id) || title == "" {
			continue
		}
		ps := mapRAGFlowParseStatus(item["run"])
		if statusFilter != "" && ps != statusFilter {
			continue
		}
		enabled := parseRAGFlowEnabled(item["status"])
		docs = append(docs, kp.DocumentSummary{
			DocumentID:  id,
			Title:       title,
			MimeType:    guessSafeMimeType(str(item["type"]), title),
			SizeBytes:   nonNegInt64(item["size"]),
			ChunkCount:  nonNegInt(item["chunk_count"]),
			ParseStatus: ps,
			Enabled:     enabled,
			Version:     sanitizeSingleLine(str(item["version"]), 128),
			ContentHash: sanitizeSingleLine(str(item["content_hash"]), 128),
			UpdatedAt:   parseTimestampRFC3339(item["update_time"]),
		})
	}
	var nextCursor string
	if len(rawDocs) >= limit {
		nextCursor = encodePageCursor(page + 1)
	}
	var totalPtr *int
	if t, ok := parseOptionalInt(data["total"]); ok && t >= 0 {
		totalPtr = &t
	}
	return kp.ListDocumentsResult{
		Documents:  docs,
		NextCursor: nextCursor,
		Total:      totalPtr,
	}, nil
}

func (p *ragflowProvider) GetDocument(ctx context.Context, req kp.GetDocumentRequest) (kp.DocumentDetail, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.DocumentDetail{}, err
	}
	item, err := fetchRAGFlowDocument(ctx, c, req.DatasetRef, req.DocumentID)
	if err != nil {
		return kp.DocumentDetail{}, err
	}
	meta := map[string]string{}
	if cm := sanitizeSingleLine(str(item["chunk_method"]), 128); cm != "" {
		meta["chunkMethod"] = cm
	}
	return kp.DocumentDetail{
		DocumentID:   req.DocumentID,
		DatasetRef:   req.DatasetRef,
		Title:        sanitizeSingleLine(str(item["name"]), 256),
		MimeType:     guessSafeMimeType(str(item["type"]), str(item["name"])),
		SizeBytes:    nonNegInt64(item["size"]),
		ChunkCount:   nonNegInt(item["chunk_count"]),
		ParseStatus:  mapRAGFlowParseStatus(item["run"]),
		ParseMessage: c.redact(str(item["progress_msg"])),
		Enabled:      parseRAGFlowEnabled(item["status"]),
		Version:      sanitizeSingleLine(str(item["version"]), 128),
		ContentHash:  sanitizeSingleLine(str(item["content_hash"]), 128),
		UpdatedAt:    parseTimestampRFC3339(item["update_time"]),
		Metadata:     nonEmptyMeta(meta),
	}, nil
}

func fetchRAGFlowDocument(ctx context.Context, c *ragflowClient, datasetRef, docID string) (object, error) {
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/datasets/"+url.PathEscape(datasetRef)+"/documents", url.Values{"id": {docID}}, nil)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	data := obj(doc["data"])
	rawDocs, _ := data["docs"].([]any)
	if rawDocs == nil {
		rawDocs, _ = doc["data"].([]any)
	}
	for _, raw := range rawDocs {
		item := obj(raw)
		if str(item["id"]) == docID {
			return item, nil
		}
	}
	return nil, kp.NewProviderError(kp.CodeNotFound, "RAGFlow document not found")
}

func (p *ragflowProvider) ListChunks(ctx context.Context, req kp.ListChunksRequest) (kp.ListChunksResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.ListChunksResult{}, err
	}
	page, err := decodePageCursor(req.Cursor)
	if err != nil {
		return kp.ListChunksResult{}, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultPageLimit
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}
	q := url.Values{
		"page":      {strconv.Itoa(page)},
		"page_size": {strconv.Itoa(limit)},
	}
	if qText := strings.TrimSpace(req.Query); qText != "" {
		q.Set("keywords", sanitizeSingleLine(qText, kp.MaxChunkQueryBytes))
	}
	route := "/datasets/" + url.PathEscape(req.DatasetRef) + "/documents/" + url.PathEscape(req.DocumentID) + "/chunks"
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, route, q, nil)
	if err != nil {
		return kp.ListChunksResult{}, err
	}
	if doc == nil {
		return kp.ListChunksResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	data := obj(doc["data"])
	rawChunks, _ := data["chunks"].([]any)
	chunks := make([]kp.ChunkItem, 0, len(rawChunks))
	for i, raw := range rawChunks {
		item := obj(raw)
		cid := sanitizeSingleLine(str(item["id"]), 128)
		text := sanitizeMultiline(str(item["content"]), kp.MaxChunkTextBytes)
		if !safeIDRe.MatchString(cid) || text == "" {
			continue
		}
		chunks = append(chunks, kp.ChunkItem{
			ChunkID:    cid,
			DocumentID: req.DocumentID,
			Position:   i,
			Text:       text,
			Enabled:    parseRAGFlowChunkAvailable(item["available"]),
			Version:    sanitizeSingleLine(str(item["version"]), 128),
			Keywords:   cleanUniqueList(item["important_keywords"], kp.MaxKeywords, 64),
			Questions:  cleanUniqueList(item["questions"], kp.MaxQuestions, 256),
			Location:   parseRAGFlowLocation(item["positions"]),
		})
	}
	var nextCursor string
	if len(rawChunks) >= limit {
		nextCursor = encodePageCursor(page + 1)
	}
	var totalPtr *int
	if t, ok := parseOptionalInt(data["total"]); ok && t >= 0 {
		totalPtr = &t
	}
	return kp.ListChunksResult{
		Chunks:     chunks,
		NextCursor: nextCursor,
		Total:      totalPtr,
	}, nil
}

func (p *ragflowProvider) Retrieve(ctx context.Context, req kp.RetrieveRequest) (kp.RetrieveResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.RetrieveResult{}, err
	}
	datasetRef := strings.TrimSpace(req.DatasetRef)
	if datasetRef == "" {
		datasetRef = c.defaultDatasetID
	}
	if datasetRef == "" {
		return kp.RetrieveResult{}, kp.NewProviderError(kp.CodeInvalidInput, "RAGFlow retrieve requires datasetRef or defaultDatasetId")
	}

	payload := object{
		"question":    req.Query,
		"dataset_ids": []string{datasetRef},
		"top_k":       req.TopK,
		"page":        1,
		"page_size":   req.TopK,
	}
	if req.MinimumScore != nil {
		payload["similarity_threshold"] = *req.MinimumScore
	}
	reranked := false
	if len(req.Params) > 0 {
		var params struct {
			SimilarityThreshold    *float64 `json:"similarityThreshold,omitempty"`
			VectorSimilarityWeight *float64 `json:"vectorSimilarityWeight,omitempty"`
			Keyword                *bool    `json:"keyword,omitempty"`
			Highlight              *bool    `json:"highlight,omitempty"`
			RerankID               string   `json:"rerankId,omitempty"`
		}
		if kp.DecodeStrictWithLimit(req.Params, &params, kp.MaxConfigBytes) != nil {
			return kp.RetrieveResult{}, kp.NewProviderError(kp.CodeInvalidInput, "invalid RAGFlow retrieval params")
		}
		if params.SimilarityThreshold != nil && req.MinimumScore == nil {
			payload["similarity_threshold"] = *params.SimilarityThreshold
		}
		if params.VectorSimilarityWeight != nil {
			payload["vector_similarity_weight"] = *params.VectorSimilarityWeight
		}
		if params.Keyword != nil {
			payload["keyword"] = *params.Keyword
		}
		if params.Highlight != nil {
			payload["highlight"] = *params.Highlight
		}
		if rid := sanitizeSingleLine(params.RerankID, 128); rid != "" {
			payload["rerank_id"] = rid
			reranked = true
		}
	}

	started := p.nowUTC()
	doc, outcome, err := c.doJSON(ctx, http.MethodPost, "/retrieval", nil, payload)
	if err != nil {
		return kp.RetrieveResult{}, err
	}
	if doc == nil {
		return kp.RetrieveResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	data := obj(doc["data"])
	rawChunks, _ := data["chunks"].([]any)
	hits := make([]kp.RetrievalHit, 0, min(len(rawChunks), req.TopK))
	docSet := make(map[string]struct{})
	for _, raw := range rawChunks {
		if len(hits) >= req.TopK || len(hits) >= kp.MaxHitsPerRetrieve {
			break
		}
		item := obj(raw)
		docID := sanitizeSingleLine(str(item["document_id"]), 128)
		chunkID := sanitizeSingleLine(str(item["id"]), 128)
		snippet := sanitizeMultiline(str(item["content"]), kp.MaxSnippetBytes)
		if !safeIDRe.MatchString(docID) || !safeIDRe.MatchString(chunkID) || snippet == "" {
			continue
		}
		title := sanitizeSingleLine(str(item["document_keyword"]), 256)
		if title == "" {
			title = sanitizeSingleLine(str(item["document_name"]), 256)
		}
		if title == "" {
			title = docID
		}
		score, _ := parseFloat(item["similarity"])
		score = clampScore(score)
		if req.MinimumScore != nil && score < *req.MinimumScore {
			continue
		}
		docSet[docID] = struct{}{}
		srcVersion := sanitizeSingleLine(str(item["document_version"]), 128)
		contentDigest := sanitizeSingleLine(str(item["content_hash"]), 128)
		meta := map[string]string{}
		if contentDigest != "" {
			meta["contentDigest"] = contentDigest
		}
		if hl := sanitizeSingleLine(str(item["highlight"]), 512); hl != "" {
			meta["highlight"] = hl
		}
		// External RAGFlow hits may NEVER self-escalate to host_verified.
		trust := kp.CitationTrustUnverifiedClue
		if srcVersion != "" && contentDigest != "" {
			trust = kp.CitationTrustSnapshotVerifiable
		}
		hits = append(hits, kp.RetrievalHit{
			Rank:          len(hits),
			DatasetRef:    datasetRef,
			DocumentID:    docID,
			ChunkID:       chunkID,
			Title:         title,
			Snippet:       snippet,
			Score:         score,
			CitationTrust: trust,
			SourceVersion: srcVersion,
			Location:      parseRAGFlowLocation(item["positions"]),
			Metadata:      nonEmptyMeta(meta),
		})
	}
	return kp.RetrieveResult{
		ProviderType: "ragflow",
		DatasetRef:   datasetRef,
		Hits:         hits,
		Truncated:    len(rawChunks) > len(hits),
		Metrics: &kp.RetrieveMetrics{
			DurationMS:   max(p.nowUTC().Sub(started).Milliseconds(), 0),
			SearchedDocs: len(docSet),
			Reranked:     reranked,
		},
	}, nil
}

func (p *ragflowProvider) ExportPipelineDSL(ctx context.Context, req kp.ExportPipelineDSLRequest) (kp.PipelineDSLExport, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.PipelineDSLExport{}, err
	}
	item, err := fetchRAGFlowDataset(ctx, c, req.DatasetRef)
	if err != nil {
		return kp.PipelineDSLExport{}, err
	}
	parserCfg := c.egress.ScrubValue(item["parser_config"])
	dslDoc := object{
		"name":           sanitizeSingleLine(str(item["name"]), 128),
		"sourceVendor":   "ragflow",
		"datasetRef":     req.DatasetRef,
		"chunkMethod":    sanitizeSingleLine(str(item["chunk_method"]), 64),
		"embeddingModel": sanitizeSingleLine(str(item["embedding_model"]), 128),
		"parserConfig":   parserCfg,
		"steps": []object{
			{"id": "parse", "kind": "pdf_parser", "config": object{"chunkMethod": sanitizeSingleLine(str(item["chunk_method"]), 64)}},
			{"id": "index", "kind": "semantic_index", "config": object{"embeddingModel": sanitizeSingleLine(str(item["embedding_model"]), 128)}},
			{"id": "retrieve", "kind": "hybrid_retrieval", "config": object{"vectorSimilarityWeight": 0.3}},
		},
	}
	rawDSL, err := json.Marshal(dslDoc)
	if err != nil || len(rawDSL) > kp.MaxPipelineDSLBytes {
		return kp.PipelineDSLExport{}, kp.NewProviderError(kp.CodeUnavailable, "cannot encode RAGFlow pipeline DSL")
	}
	return kp.PipelineDSLExport{
		SourceVendor:        "ragflow",
		DatasetRef:          req.DatasetRef,
		DSLVersion:          "ragflow-v1",
		DSLJSON:             string(rawDSL),
		CredentialsStripped: true,
	}, nil
}

func mapRAGFlowParseStatus(v any) kp.ParseStatus {
	s := strings.ToUpper(strings.TrimSpace(fmt.Sprint(v)))
	switch s {
	case "0", "UNSTART", "PENDING":
		return kp.ParseStatusPending
	case "1", "RUNNING", "PARSING":
		return kp.ParseStatusParsing
	case "3", "DONE", "READY":
		return kp.ParseStatusReady
	case "4", "FAIL", "FAILED":
		return kp.ParseStatusFailed
	case "2", "CANCEL", "CANCELED", "STALE":
		return kp.ParseStatusStale
	default:
		return kp.ParseStatusUnsupported
	}
}

func parseRAGFlowEnabled(v any) *bool {
	switch x := v.(type) {
	case bool:
		b := x
		return &b
	case string:
		s := strings.TrimSpace(strings.ToLower(x))
		if s == "1" || s == "true" || s == "enabled" {
			b := true
			return &b
		}
		if s == "0" || s == "false" || s == "disabled" {
			b := false
			return &b
		}
	case jsonNumber:
		if i, err := x.Int64(); err == nil {
			b := i != 0
			return &b
		}
	}
	return nil
}

func parseRAGFlowChunkAvailable(v any) *bool {
	if v == nil {
		return nil
	}
	return parseRAGFlowEnabled(v)
}

func parseRAGFlowLocation(v any) *kp.HitLocation {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	first, ok := arr[0].([]any)
	if !ok || len(first) < 5 {
		return nil
	}
	pageVal, okPage := parseOptionalInt(first[0])
	x0, ok0 := parseFloat(first[1])
	x1, ok1 := parseFloat(first[2])
	y0, ok2 := parseFloat(first[3])
	y1, ok3 := parseFloat(first[4])
	if !okPage || pageVal < 1 || !ok0 || !ok1 || !ok2 || !ok3 {
		return nil
	}
	return &kp.HitLocation{
		Kind: kp.LocationPDFPage,
		Page: &pageVal,
		BBox: []float64{x0, y0, x1, y1},
	}
}

func cleanUniqueList(v any, maxItems, maxBytes int) []string {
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

func guessSafeMimeType(rawType, name string) string {
	lower := strings.ToLower(strings.TrimSpace(rawType))
	if strings.Contains(lower, "/") {
		return lower
	}
	ext := lower
	if ext == "" {
		if idx := strings.LastIndex(name, "."); idx >= 0 {
			ext = strings.ToLower(name[idx+1:])
		}
	}
	switch ext {
	case "pdf":
		return "application/pdf"
	case "md", "markdown":
		return "text/markdown"
	case "txt":
		return "text/plain"
	case "json":
		return "application/json"
	case "xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case "docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	default:
		return "application/octet-stream"
	}
}

func nonEmptyMeta(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	clean := make(map[string]string, len(m))
	for k, v := range m {
		if metaKeyRe.MatchString(k) && v != "" {
			clean[k] = sanitizeSingleLine(v, kp.MaxMetadataValueBytes)
		}
	}
	if len(clean) == 0 {
		return nil
	}
	return clean
}
