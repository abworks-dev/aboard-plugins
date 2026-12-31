package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
)

func (p *qdrantLocalProvider) TestConnection(ctx context.Context, req kp.TestConnectionRequest) (kp.TestConnectionResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.TestConnectionResult{}, err
	}
	started := p.nowUTC()
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/healthz", nil, nil)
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
	return kp.TestConnectionResult{
		OK:            true,
		Summary:       "已连接到本机托管 Qdrant 向量引擎（127.0.0.1 回环隔离）",
		ServerVersion: sanitizeSingleLine(str(doc["version"]), 64),
		LatencyMS:     latency,
		AccountLabel:  c.egress.BaseURL().Host,
	}, nil
}

func (p *qdrantLocalProvider) ListDatasets(ctx context.Context, req kp.ListDatasetsRequest) (kp.ListDatasetsResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.ListDatasetsResult{}, err
	}
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/collections", nil, nil)
	if err != nil {
		return kp.ListDatasetsResult{}, err
	}
	if doc == nil {
		return kp.ListDatasetsResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	result := obj(doc["result"])
	rows, _ := result["collections"].([]any)
	datasets := make([]kp.DatasetSummary, 0, len(rows))
	for _, raw := range rows {
		item := obj(raw)
		name := sanitizeSingleLine(str(item["name"]), 128)
		if !safeIDRe.MatchString(name) {
			continue
		}
		datasets = append(datasets, kp.DatasetSummary{
			DatasetRef:  name,
			Name:        name,
			Description: sanitizeSingleLine(str(item["description"]), kp.MaxDescriptionBytes),
			Profile:     "qdrant-vector",
			ChunkCount:  nonNegInt(item["points_count"]),
		})
	}
	total := len(datasets)
	return kp.ListDatasetsResult{Datasets: datasets, Total: &total}, nil
}

func (p *qdrantLocalProvider) GetDataset(ctx context.Context, req kp.GetDatasetRequest) (kp.DatasetDetail, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.DatasetDetail{}, err
	}
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/collections/"+url.PathEscape(req.DatasetRef), nil, nil)
	if err != nil {
		return kp.DatasetDetail{}, err
	}
	if doc == nil {
		return kp.DatasetDetail{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	res := obj(doc["result"])
	if res == nil {
		return kp.DatasetDetail{}, kp.NewProviderError(kp.CodeNotFound, "Qdrant collection not found")
	}
	meta := map[string]string{}
	if st := sanitizeSingleLine(str(res["status"]), 64); st != "" {
		meta["collectionStatus"] = st
	}
	return kp.DatasetDetail{
		DatasetRef: req.DatasetRef,
		Name:       req.DatasetRef,
		Profile:    "qdrant-vector",
		ChunkCount: nonNegInt(res["points_count"]),
		Metadata:   nonEmptyMeta(meta),
	}, nil
}

func (p *qdrantLocalProvider) ListDocuments(ctx context.Context, req kp.ListDocumentsRequest) (kp.ListDocumentsResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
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
	route := fmt.Sprintf("/collections/%s/points/scroll", url.PathEscape(req.DatasetRef))
	doc, outcome, err := c.doJSON(ctx, http.MethodPost, route, nil, object{"limit": limit, "with_payload": true})
	if err != nil {
		return kp.ListDocumentsResult{}, err
	}
	if doc == nil {
		return kp.ListDocumentsResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	res := obj(doc["result"])
	points, _ := res["points"].([]any)
	seen := make(map[string]struct{})
	docs := make([]kp.DocumentSummary, 0, len(points))
	for _, raw := range points {
		pt := obj(raw)
		payload := obj(pt["payload"])
		docID := sanitizeSingleLine(str(payload["document_id"]), 128)
		if !safeIDRe.MatchString(docID) {
			continue
		}
		if _, dup := seen[docID]; dup {
			continue
		}
		seen[docID] = struct{}{}
		title := sanitizeSingleLine(str(payload["title"]), 256)
		if title == "" {
			title = docID
		}
		enabled := true
		docs = append(docs, kp.DocumentSummary{
			DocumentID:  docID,
			Title:       title,
			MimeType:    "text/plain",
			ChunkCount:  1,
			ParseStatus: kp.ParseStatusReady,
			Enabled:     &enabled,
			Version:     sanitizeSingleLine(str(payload["source_version"]), 128),
			ContentHash: sanitizeSingleLine(str(payload["content_hash"]), 128),
		})
	}
	total := len(docs)
	return kp.ListDocumentsResult{Documents: docs, Total: &total}, nil
}

func (p *qdrantLocalProvider) ListChunks(ctx context.Context, req kp.ListChunksRequest) (kp.ListChunksResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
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
	route := fmt.Sprintf("/collections/%s/points/scroll", url.PathEscape(req.DatasetRef))
	filter := object{
		"must": []object{
			{"key": "document_id", "match": object{"value": req.DocumentID}},
		},
	}
	doc, outcome, err := c.doJSON(ctx, http.MethodPost, route, nil, object{"limit": limit, "with_payload": true, "filter": filter})
	if err != nil {
		return kp.ListChunksResult{}, err
	}
	if doc == nil {
		return kp.ListChunksResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	res := obj(doc["result"])
	points, _ := res["points"].([]any)
	chunks := make([]kp.ChunkItem, 0, len(points))
	for i, raw := range points {
		pt := obj(raw)
		payload := obj(pt["payload"])
		cid := sanitizeSingleLine(fmt.Sprint(pt["id"]), 128)
		text := sanitizeMultiline(str(payload["text"]), kp.MaxChunkTextBytes)
		if !safeIDRe.MatchString(cid) || text == "" {
			continue
		}
		enabled := true
		chunks = append(chunks, kp.ChunkItem{
			ChunkID:    cid,
			DocumentID: req.DocumentID,
			Position:   i,
			Text:       text,
			Enabled:    &enabled,
			Version:    sanitizeSingleLine(str(payload["source_version"]), 128),
			Location:   &kp.HitLocation{Kind: kp.LocationExternalChunk},
		})
	}
	total := len(chunks)
	return kp.ListChunksResult{Chunks: chunks, Total: &total}, nil
}

func (p *qdrantLocalProvider) Retrieve(ctx context.Context, req kp.RetrieveRequest) (kp.RetrieveResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.RetrieveResult{}, err
	}
	datasetRef := strings.TrimSpace(req.DatasetRef)
	if datasetRef == "" {
		datasetRef = c.defaultDatasetID
	}
	if datasetRef == "" {
		datasetRef = "workspace_kb"
	}

	payload := object{
		"query":        req.Query,
		"limit":        req.TopK,
		"with_payload": true,
	}
	if req.MinimumScore != nil {
		payload["score_threshold"] = *req.MinimumScore
	}

	started := p.nowUTC()
	route := fmt.Sprintf("/collections/%s/points/query", url.PathEscape(datasetRef))
	doc, outcome, err := c.doJSON(ctx, http.MethodPost, route, nil, payload)
	if err != nil {
		return kp.RetrieveResult{}, err
	}
	if doc == nil {
		return kp.RetrieveResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	res := obj(doc["result"])
	points, _ := res["points"].([]any)
	hits := make([]kp.RetrievalHit, 0, min(len(points), req.TopK))
	docSet := make(map[string]struct{})
	for _, raw := range points {
		if len(hits) >= req.TopK || len(hits) >= kp.MaxHitsPerRetrieve {
			break
		}
		pt := obj(raw)
		pl := obj(pt["payload"])
		docID := sanitizeSingleLine(str(pl["document_id"]), 128)
		chunkID := sanitizeSingleLine(fmt.Sprint(pt["id"]), 128)
		snippet := sanitizeMultiline(str(pl["text"]), kp.MaxSnippetBytes)
		if !safeIDRe.MatchString(docID) || !safeIDRe.MatchString(chunkID) || snippet == "" {
			continue
		}
		title := sanitizeSingleLine(str(pl["title"]), 256)
		if title == "" {
			title = docID
		}
		score, _ := parseFloat(pt["score"])
		score = clampScore(score)
		if req.MinimumScore != nil && score < *req.MinimumScore {
			continue
		}
		docSet[docID] = struct{}{}
		srcVer := sanitizeSingleLine(str(pl["source_version"]), 128)
		contentHash := sanitizeSingleLine(str(pl["content_hash"]), 128)
		meta := map[string]string{}
		if contentHash != "" {
			meta["contentDigest"] = contentHash
		}
		trust := kp.CitationTrustUnverifiedClue
		if srcVer != "" && contentHash != "" {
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
			SourceVersion: srcVer,
			Location:      &kp.HitLocation{Kind: kp.LocationExternalChunk},
			Metadata:      nonEmptyMeta(meta),
		})
	}
	return kp.RetrieveResult{
		ProviderType: "qdrant-local",
		DatasetRef:   datasetRef,
		Hits:         hits,
		Truncated:    len(points) > len(hits),
		Metrics: &kp.RetrieveMetrics{
			DurationMS:   max(p.nowUTC().Sub(started).Milliseconds(), 0),
			SearchedDocs: len(docSet),
		},
	}, nil
}
