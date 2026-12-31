package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
)

func (p *maxkbProvider) TestConnection(ctx context.Context, req kp.TestConnectionRequest) (kp.TestConnectionResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.TestConnectionResult{}, err
	}
	started := p.nowUTC()
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/dataset", nil, nil)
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
	rows, _ := extractListAndTotal(doc["data"])
	return kp.TestConnectionResult{
		OK:           true,
		Summary:      sanitizeSingleLine(fmt.Sprintf("已连接到 MaxKB 知识库服务（探测到 %d 个知识库）", len(rows)), kp.MaxSummaryBytes),
		LatencyMS:    latency,
		AccountLabel: c.egress.BaseURL().Host,
	}, nil
}

func (p *maxkbProvider) ListDatasets(ctx context.Context, req kp.ListDatasetsRequest) (kp.ListDatasetsResult, error) {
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
	q := url.Values{}
	var nameFilter string
	for k, v := range req.Filters {
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		switch k {
		case "query", "name":
			nameFilter = sanitizeSingleLine(val, 256)
			q.Set("name", nameFilter)
		default:
			return kp.ListDatasetsResult{}, kp.NewProviderError(kp.CodeInvalidInput, "unsupported MaxKB list_datasets filter")
		}
	}

	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/dataset", q, nil)
	if err != nil {
		return kp.ListDatasetsResult{}, err
	}
	if doc == nil {
		return kp.ListDatasetsResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rawRows, totalPtr := extractListAndTotal(doc["data"])
	if rawRows == nil {
		return kp.ListDatasetsResult{}, kp.NewProviderError(kp.CodeUnavailable, "MaxKB list_datasets returned non-array data")
	}
	filtered := make([]kp.DatasetSummary, 0, len(rawRows))
	lowerFilter := strings.ToLower(nameFilter)
	for _, raw := range rawRows {
		item := obj(raw)
		id := sanitizeSingleLine(str(item["id"]), 128)
		name := sanitizeSingleLine(str(item["name"]), 256)
		if !safeIDRe.MatchString(id) || name == "" {
			continue
		}
		if lowerFilter != "" && !strings.Contains(strings.ToLower(name), lowerFilter) {
			continue
		}
		filtered = append(filtered, kp.DatasetSummary{
			DatasetRef:     id,
			Name:           name,
			Description:    sanitizeSingleLine(str(item["desc"]), kp.MaxDescriptionBytes),
			Profile:        mapMaxKBDatasetType(item["type"]),
			EmbeddingModel: sanitizeSingleLine(str(item["embedding_mode_id"]), 256),
			DocumentCount:  nonNegInt(item["document_count"]),
			ChunkCount:     nonNegInt(item["paragraph_count"]),
			UpdatedAt:      parseTimestampRFC3339(item["update_time"]),
		})
	}

	totalCount := len(filtered)
	if totalPtr == nil {
		totalPtr = &totalCount
	}
	// Apply deterministic client-side slicing if upstream returned the full catalog.
	start := (page - 1) * limit
	var nextCursor string
	if start >= len(filtered) {
		filtered = []kp.DatasetSummary{}
	} else {
		end := start + limit
		if end < len(filtered) {
			nextCursor = encodePageCursor(page + 1)
		} else {
			end = len(filtered)
		}
		filtered = filtered[start:end]
	}

	return kp.ListDatasetsResult{
		Datasets:   filtered,
		NextCursor: nextCursor,
		Total:      totalPtr,
	}, nil
}

func (p *maxkbProvider) GetDataset(ctx context.Context, req kp.GetDatasetRequest) (kp.DatasetDetail, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.DatasetDetail{}, err
	}
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/dataset/"+url.PathEscape(req.DatasetRef), nil, nil)
	if err != nil {
		return kp.DatasetDetail{}, err
	}
	if doc == nil {
		return kp.DatasetDetail{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	item := obj(doc["data"])
	if item == nil {
		return kp.DatasetDetail{}, kp.NewProviderError(kp.CodeNotFound, "MaxKB dataset not found")
	}
	id := sanitizeSingleLine(str(item["id"]), 128)
	name := sanitizeSingleLine(str(item["name"]), 256)
	if id == "" || id != req.DatasetRef || name == "" {
		return kp.DatasetDetail{}, kp.NewProviderError(kp.CodeNotFound, "MaxKB dataset not found")
	}
	meta := map[string]string{}
	if charLen := nonNegInt(item["char_length"]); charLen > 0 {
		meta["charLength"] = strconv.Itoa(charLen)
	}
	if dtype := mapMaxKBDatasetType(item["type"]); dtype != "" {
		meta["datasetType"] = dtype
	}
	return kp.DatasetDetail{
		DatasetRef:     id,
		Name:           name,
		Description:    sanitizeSingleLine(str(item["desc"]), kp.MaxDescriptionBytes),
		Profile:        mapMaxKBDatasetType(item["type"]),
		EmbeddingModel: sanitizeSingleLine(str(item["embedding_mode_id"]), 256),
		DocumentCount:  nonNegInt(item["document_count"]),
		ChunkCount:     nonNegInt(item["paragraph_count"]),
		UpdatedAt:      parseTimestampRFC3339(item["update_time"]),
		Metadata:       nonEmptyMeta(meta),
	}, nil
}

func (p *maxkbProvider) ListDocuments(ctx context.Context, req kp.ListDocumentsRequest) (kp.ListDocumentsResult, error) {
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
	q := url.Values{}
	var statusFilter kp.ParseStatus
	for k, v := range req.Filters {
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		switch k {
		case "query", "name":
			q.Set("name", sanitizeSingleLine(val, 256))
		case "parseStatus":
			statusFilter = kp.ParseStatus(strings.ToLower(val))
		default:
			return kp.ListDocumentsResult{}, kp.NewProviderError(kp.CodeInvalidInput, "unsupported MaxKB list_documents filter")
		}
	}

	route := fmt.Sprintf("/dataset/%s/document/%d/%d", url.PathEscape(req.DatasetRef), page, limit)
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, route, q, nil)
	if err != nil {
		return kp.ListDocumentsResult{}, err
	}
	if doc == nil {
		return kp.ListDocumentsResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rawDocs, totalPtr := extractListAndTotal(doc["data"])
	docs := make([]kp.DocumentSummary, 0, len(rawDocs))
	for _, raw := range rawDocs {
		item := obj(raw)
		id := sanitizeSingleLine(str(item["id"]), 128)
		title := sanitizeSingleLine(str(item["name"]), 256)
		if !safeIDRe.MatchString(id) || title == "" {
			continue
		}
		ps := mapMaxKBParseStatus(item["status"])
		if statusFilter != "" && ps != statusFilter {
			continue
		}
		docs = append(docs, kp.DocumentSummary{
			DocumentID:  id,
			Title:       title,
			MimeType:    guessSafeMimeType(str(item["type"]), title),
			SizeBytes:   nonNegInt64(item["char_length"]),
			ChunkCount:  nonNegInt(item["paragraph_count"]),
			ParseStatus: ps,
			Enabled:     parseOptionalBool(item["is_active"]),
			Version:     sanitizeSingleLine(str(item["version"]), 128),
			ContentHash: sanitizeSingleLine(str(item["content_hash"]), 128),
			UpdatedAt:   parseTimestampRFC3339(item["update_time"]),
		})
	}
	var nextCursor string
	if totalPtr != nil {
		if page*limit < *totalPtr {
			nextCursor = encodePageCursor(page + 1)
		}
	} else if len(rawDocs) >= limit {
		nextCursor = encodePageCursor(page + 1)
	}
	return kp.ListDocumentsResult{
		Documents:  docs,
		NextCursor: nextCursor,
		Total:      totalPtr,
	}, nil
}

func (p *maxkbProvider) GetDocument(ctx context.Context, req kp.GetDocumentRequest) (kp.DocumentDetail, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.DocumentDetail{}, err
	}
	route := fmt.Sprintf("/dataset/%s/document/%s", url.PathEscape(req.DatasetRef), url.PathEscape(req.DocumentID))
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, route, nil, nil)
	if err != nil {
		return kp.DocumentDetail{}, err
	}
	if doc == nil {
		return kp.DocumentDetail{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	item := obj(doc["data"])
	if item == nil {
		return kp.DocumentDetail{}, kp.NewProviderError(kp.CodeNotFound, "MaxKB document not found")
	}
	id := sanitizeSingleLine(str(item["id"]), 128)
	title := sanitizeSingleLine(str(item["name"]), 256)
	if id == "" || id != req.DocumentID || title == "" {
		return kp.DocumentDetail{}, kp.NewProviderError(kp.CodeNotFound, "MaxKB document not found")
	}
	meta := map[string]string{}
	if hitMethod := sanitizeSingleLine(str(item["hit_handling_method"]), 64); hitMethod != "" {
		meta["hitHandlingMethod"] = hitMethod
	}
	return kp.DocumentDetail{
		DocumentID:  id,
		DatasetRef:  req.DatasetRef,
		Title:       title,
		MimeType:    guessSafeMimeType(str(item["type"]), title),
		SizeBytes:   nonNegInt64(item["char_length"]),
		ChunkCount:  nonNegInt(item["paragraph_count"]),
		ParseStatus: mapMaxKBParseStatus(item["status"]),
		Enabled:     parseOptionalBool(item["is_active"]),
		Version:     sanitizeSingleLine(str(item["version"]), 128),
		ContentHash: sanitizeSingleLine(str(item["content_hash"]), 128),
		UpdatedAt:   parseTimestampRFC3339(item["update_time"]),
		Metadata:    nonEmptyMeta(meta),
	}, nil
}

func (p *maxkbProvider) ListChunks(ctx context.Context, req kp.ListChunksRequest) (kp.ListChunksResult, error) {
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
	q := url.Values{}
	if qText := strings.TrimSpace(req.Query); qText != "" {
		q.Set("content", sanitizeSingleLine(qText, kp.MaxChunkQueryBytes))
	}
	route := fmt.Sprintf("/dataset/%s/document/%s/paragraph/%d/%d", url.PathEscape(req.DatasetRef), url.PathEscape(req.DocumentID), page, limit)
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, route, q, nil)
	if err != nil {
		return kp.ListChunksResult{}, err
	}
	if doc == nil {
		return kp.ListChunksResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rawChunks, totalPtr := extractListAndTotal(doc["data"])
	chunks := make([]kp.ChunkItem, 0, len(rawChunks))
	for i, raw := range rawChunks {
		item := obj(raw)
		cid := sanitizeSingleLine(str(item["id"]), 128)
		text := sanitizeMultiline(str(item["content"]), kp.MaxChunkTextBytes)
		if !safeIDRe.MatchString(cid) || text == "" {
			continue
		}
		meta := map[string]string{}
		if heading := sanitizeSingleLine(str(item["title"]), 256); heading != "" {
			meta["paragraphTitle"] = heading
		}
		chunks = append(chunks, kp.ChunkItem{
			ChunkID:    cid,
			DocumentID: req.DocumentID,
			Position:   (page-1)*limit + i,
			Text:       text,
			Enabled:    parseOptionalBool(item["is_active"]),
			Version:    sanitizeSingleLine(str(item["version"]), 128),
			Location:   &kp.HitLocation{Kind: kp.LocationExternalChunk},
			Metadata:   nonEmptyMeta(meta),
		})
	}
	var nextCursor string
	if totalPtr != nil {
		if page*limit < *totalPtr {
			nextCursor = encodePageCursor(page + 1)
		}
	} else if len(rawChunks) >= limit {
		nextCursor = encodePageCursor(page + 1)
	}
	return kp.ListChunksResult{
		Chunks:     chunks,
		NextCursor: nextCursor,
		Total:      totalPtr,
	}, nil
}

func (p *maxkbProvider) Retrieve(ctx context.Context, req kp.RetrieveRequest) (kp.RetrieveResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.RetrieveResult{}, err
	}
	datasetRef := strings.TrimSpace(req.DatasetRef)
	if datasetRef == "" {
		datasetRef = c.defaultDatasetID
	}
	if datasetRef == "" {
		return kp.RetrieveResult{}, kp.NewProviderError(kp.CodeInvalidInput, "MaxKB retrieve requires datasetRef or defaultDatasetId")
	}

	searchMode := "blend"
	similarity := 0.0
	if req.MinimumScore != nil {
		similarity = *req.MinimumScore
	}
	if len(req.Params) > 0 {
		var params struct {
			SearchMode string   `json:"searchMode,omitempty"`
			Similarity *float64 `json:"similarity,omitempty"`
		}
		if kp.DecodeStrictWithLimit(req.Params, &params, kp.MaxConfigBytes) != nil {
			return kp.RetrieveResult{}, kp.NewProviderError(kp.CodeInvalidInput, "invalid MaxKB retrieval params")
		}
		if m := strings.ToLower(strings.TrimSpace(params.SearchMode)); m != "" {
			if m != "embedding" && m != "keywords" && m != "blend" {
				return kp.RetrieveResult{}, kp.NewProviderError(kp.CodeInvalidInput, "unsupported MaxKB searchMode")
			}
			searchMode = m
		}
		if params.Similarity != nil && req.MinimumScore == nil {
			similarity = *params.Similarity
		}
	}

	payload := object{
		"query_text":  req.Query,
		"top_number":  req.TopK,
		"similarity":  similarity,
		"search_mode": searchMode,
	}
	started := p.nowUTC()
	route := fmt.Sprintf("/dataset/%s/hit_test", url.PathEscape(datasetRef))
	doc, outcome, err := c.doJSON(ctx, http.MethodPost, route, nil, payload)
	if err != nil {
		return kp.RetrieveResult{}, err
	}
	if doc == nil {
		return kp.RetrieveResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rawHits, _ := extractListAndTotal(doc["data"])
	hits := make([]kp.RetrievalHit, 0, min(len(rawHits), req.TopK))
	docSet := make(map[string]struct{})
	for _, raw := range rawHits {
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
		title := sanitizeSingleLine(str(item["document_name"]), 256)
		if title == "" {
			title = sanitizeSingleLine(str(item["title"]), 256)
		}
		if title == "" {
			title = docID
		}
		score, okScore := parseFloat(item["comprehensive_score"])
		if !okScore {
			score, _ = parseFloat(item["similarity"])
		}
		score = clampScore(score)
		if req.MinimumScore != nil && score < *req.MinimumScore {
			continue
		}
		docSet[docID] = struct{}{}
		srcVersion := sanitizeSingleLine(str(item["document_version"]), 128)
		contentDigest := sanitizeSingleLine(str(item["content_hash"]), 128)
		meta := map[string]string{"searchMode": searchMode}
		if contentDigest != "" {
			meta["contentDigest"] = contentDigest
		}
		if heading := sanitizeSingleLine(str(item["title"]), 256); heading != "" {
			meta["paragraphTitle"] = heading
		}
		// External MaxKB hits NEVER self-escalate to host_verified.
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
			Location:      &kp.HitLocation{Kind: kp.LocationExternalChunk},
			Metadata:      nonEmptyMeta(meta),
		})
	}
	return kp.RetrieveResult{
		ProviderType: "maxkb",
		DatasetRef:   datasetRef,
		Hits:         hits,
		Truncated:    len(rawHits) > len(hits),
		Metrics: &kp.RetrieveMetrics{
			DurationMS:   max(p.nowUTC().Sub(started).Milliseconds(), 0),
			SearchedDocs: len(docSet),
			Reranked:     false,
		},
	}, nil
}

func extractListAndTotal(data any) ([]any, *int) {
	if arr, ok := data.([]any); ok {
		return arr, nil
	}
	if m := obj(data); m != nil {
		var rows []any
		if r, ok := m["records"].([]any); ok {
			rows = r
		} else if r, ok := m["items"].([]any); ok {
			rows = r
		}
		var totalPtr *int
		if t, ok := parseOptionalInt(m["total"]); ok && t >= 0 {
			totalPtr = &t
		}
		return rows, totalPtr
	}
	return nil, nil
}

func mapMaxKBDatasetType(v any) string {
	s := strings.TrimSpace(fmt.Sprint(v))
	switch s {
	case "0", "general", "base":
		return "general"
	case "1", "web":
		return "web"
	default:
		if s == "" || s == "<nil>" {
			return "general"
		}
		return sanitizeSingleLine(s, 64)
	}
}

func mapMaxKBParseStatus(v any) kp.ParseStatus {
	s := strings.ToUpper(strings.TrimSpace(fmt.Sprint(v)))
	switch s {
	case "0", "PENDING", "QUEUE":
		return kp.ParseStatusPending
	case "1", "EMBEDDING", "PARSING", "RUNNING":
		return kp.ParseStatusParsing
	case "2", "SUCCESS", "READY", "DONE":
		return kp.ParseStatusReady
	case "3", "ERROR", "FAIL", "FAILED":
		return kp.ParseStatusFailed
	default:
		return kp.ParseStatusUnsupported
	}
}

func guessSafeMimeType(rawType, name string) string {
	lower := strings.ToLower(strings.TrimSpace(rawType))
	if strings.Contains(lower, "/") {
		return lower
	}
	ext := ""
	if idx := strings.LastIndex(name, "."); idx >= 0 {
		ext = strings.ToLower(name[idx+1:])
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
	case "html", "htm":
		return "text/html"
	default:
		return "application/octet-stream"
	}
}
