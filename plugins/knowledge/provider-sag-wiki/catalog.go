package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
)

func (p *sagWikiProvider) TestConnection(ctx context.Context, req kp.TestConnectionRequest) (kp.TestConnectionResult, error) {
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
		Summary:       "已连接到本机托管 SAG Wiki 运行时（127.0.0.1 回环隔离）",
		ServerVersion: sanitizeSingleLine(str(doc["version"]), 64),
		LatencyMS:     latency,
		AccountLabel:  c.egress.BaseURL().Host,
	}, nil
}

func (p *sagWikiProvider) ListDatasets(ctx context.Context, req kp.ListDatasetsRequest) (kp.ListDatasetsResult, error) {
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
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/v1/datasets", nil, nil)
	if err != nil {
		return kp.ListDatasetsResult{}, err
	}
	if doc == nil {
		return kp.ListDatasetsResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rows, _ := doc["datasets"].([]any)
	datasets := make([]kp.DatasetSummary, 0, len(rows))
	for _, raw := range rows {
		item := obj(raw)
		id := sanitizeSingleLine(str(item["id"]), 128)
		name := sanitizeSingleLine(str(item["name"]), 256)
		if !safeIDRe.MatchString(id) || name == "" {
			continue
		}
		datasets = append(datasets, kp.DatasetSummary{
			DatasetRef:    id,
			Name:          name,
			Description:   sanitizeSingleLine(str(item["description"]), kp.MaxDescriptionBytes),
			Profile:       "wiki-outline",
			DocumentCount: nonNegInt(item["documentCount"]),
			ChunkCount:    nonNegInt(item["chunkCount"]),
			UpdatedAt:     sanitizeSingleLine(str(item["updatedAt"]), 64),
		})
	}
	total := len(datasets)
	start := (page - 1) * limit
	var nextCursor string
	if start >= len(datasets) {
		datasets = []kp.DatasetSummary{}
	} else {
		end := start + limit
		if end < len(datasets) {
			nextCursor = encodePageCursor(page + 1)
		} else {
			end = len(datasets)
		}
		datasets = datasets[start:end]
	}
	return kp.ListDatasetsResult{Datasets: datasets, NextCursor: nextCursor, Total: &total}, nil
}

func (p *sagWikiProvider) GetDataset(ctx context.Context, req kp.GetDatasetRequest) (kp.DatasetDetail, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.DatasetDetail{}, err
	}
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/v1/datasets/"+url.PathEscape(req.DatasetRef), nil, nil)
	if err != nil {
		return kp.DatasetDetail{}, err
	}
	if doc == nil {
		return kp.DatasetDetail{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	item := obj(doc["dataset"])
	if item == nil {
		item = doc
	}
	id := sanitizeSingleLine(str(item["id"]), 128)
	name := sanitizeSingleLine(str(item["name"]), 256)
	if id != req.DatasetRef || name == "" {
		return kp.DatasetDetail{}, kp.NewProviderError(kp.CodeNotFound, "SAG Wiki dataset not found")
	}
	return kp.DatasetDetail{
		DatasetRef:    id,
		Name:          name,
		Description:   sanitizeSingleLine(str(item["description"]), kp.MaxDescriptionBytes),
		Profile:       "wiki-outline",
		DocumentCount: nonNegInt(item["documentCount"]),
		ChunkCount:    nonNegInt(item["chunkCount"]),
		UpdatedAt:     sanitizeSingleLine(str(item["updatedAt"]), 64),
	}, nil
}

func (p *sagWikiProvider) ListDocuments(ctx context.Context, req kp.ListDocumentsRequest) (kp.ListDocumentsResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.ListDocumentsResult{}, err
	}
	if _, err := decodePageCursor(req.Cursor); err != nil {
		return kp.ListDocumentsResult{}, err
	}
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, "/v1/datasets/"+url.PathEscape(req.DatasetRef)+"/documents", nil, nil)
	if err != nil {
		return kp.ListDocumentsResult{}, err
	}
	if doc == nil {
		return kp.ListDocumentsResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rows, _ := doc["documents"].([]any)
	out := make([]kp.DocumentSummary, 0, len(rows))
	for _, raw := range rows {
		item := obj(raw)
		id := sanitizeSingleLine(str(item["id"]), 128)
		title := sanitizeSingleLine(str(item["title"]), 256)
		if !safeIDRe.MatchString(id) || title == "" {
			continue
		}
		enabled := true
		out = append(out, kp.DocumentSummary{
			DocumentID:  id,
			Title:       title,
			MimeType:    "text/markdown",
			SizeBytes:   nonNegInt64(item["sizeBytes"]),
			ChunkCount:  nonNegInt(item["chunkCount"]),
			ParseStatus: kp.ParseStatusReady,
			Enabled:     &enabled,
			Version:     sanitizeSingleLine(str(item["version"]), 128),
			ContentHash: sanitizeSingleLine(str(item["contentHash"]), 128),
			UpdatedAt:   sanitizeSingleLine(str(item["updatedAt"]), 64),
		})
	}
	total := len(out)
	return kp.ListDocumentsResult{Documents: out, Total: &total}, nil
}

func (p *sagWikiProvider) GetDocument(ctx context.Context, req kp.GetDocumentRequest) (kp.DocumentDetail, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.DocumentDetail{}, err
	}
	route := fmt.Sprintf("/v1/datasets/%s/documents/%s", url.PathEscape(req.DatasetRef), url.PathEscape(req.DocumentID))
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, route, nil, nil)
	if err != nil {
		return kp.DocumentDetail{}, err
	}
	if doc == nil {
		return kp.DocumentDetail{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	item := obj(doc["document"])
	if item == nil {
		item = doc
	}
	id := sanitizeSingleLine(str(item["id"]), 128)
	title := sanitizeSingleLine(str(item["title"]), 256)
	if id != req.DocumentID || title == "" {
		return kp.DocumentDetail{}, kp.NewProviderError(kp.CodeNotFound, "SAG Wiki document not found")
	}
	enabled := true
	return kp.DocumentDetail{
		DocumentID:  id,
		DatasetRef:  req.DatasetRef,
		Title:       title,
		MimeType:    "text/markdown",
		SizeBytes:   nonNegInt64(item["sizeBytes"]),
		ChunkCount:  nonNegInt(item["chunkCount"]),
		ParseStatus: kp.ParseStatusReady,
		Enabled:     &enabled,
		Version:     sanitizeSingleLine(str(item["version"]), 128),
		ContentHash: sanitizeSingleLine(str(item["contentHash"]), 128),
		UpdatedAt:   sanitizeSingleLine(str(item["updatedAt"]), 64),
	}, nil
}

func (p *sagWikiProvider) ListChunks(ctx context.Context, req kp.ListChunksRequest) (kp.ListChunksResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.ListChunksResult{}, err
	}
	if _, err := decodePageCursor(req.Cursor); err != nil {
		return kp.ListChunksResult{}, err
	}
	route := fmt.Sprintf("/v1/datasets/%s/documents/%s/chunks", url.PathEscape(req.DatasetRef), url.PathEscape(req.DocumentID))
	doc, outcome, err := c.doJSON(ctx, http.MethodGet, route, nil, nil)
	if err != nil {
		return kp.ListChunksResult{}, err
	}
	if doc == nil {
		return kp.ListChunksResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rows, _ := doc["chunks"].([]any)
	chunks := make([]kp.ChunkItem, 0, len(rows))
	for i, raw := range rows {
		item := obj(raw)
		cid := sanitizeSingleLine(str(item["id"]), 128)
		text := sanitizeMultiline(str(item["text"]), kp.MaxChunkTextBytes)
		if !safeIDRe.MatchString(cid) || text == "" {
			continue
		}
		enabled := true
		meta := map[string]string{}
		if heading := sanitizeSingleLine(str(item["heading"]), 256); heading != "" {
			meta["outlineHeading"] = heading
		}
		var loc *kp.HitLocation
		if sl, okS := parseOptionalInt(item["startLine"]); okS && sl >= 1 {
			el := sl
			if v, okE := parseOptionalInt(item["endLine"]); okE && v >= sl {
				el = v
			}
			loc = &kp.HitLocation{Kind: kp.LocationTextLines, StartLine: &sl, EndLine: &el}
		} else {
			loc = &kp.HitLocation{Kind: kp.LocationExternalChunk}
		}
		chunks = append(chunks, kp.ChunkItem{
			ChunkID:    cid,
			DocumentID: req.DocumentID,
			Position:   i,
			Text:       text,
			Enabled:    &enabled,
			Version:    sanitizeSingleLine(str(item["version"]), 128),
			Location:   loc,
			Metadata:   nonEmptyMeta(meta),
		})
	}
	total := len(chunks)
	return kp.ListChunksResult{Chunks: chunks, Total: &total}, nil
}

func (p *sagWikiProvider) Retrieve(ctx context.Context, req kp.RetrieveRequest) (kp.RetrieveResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {
		return kp.RetrieveResult{}, err
	}
	datasetRef := strings.TrimSpace(req.DatasetRef)
	if datasetRef == "" {
		datasetRef = c.defaultDatasetID
	}
	if datasetRef == "" {
		datasetRef = "wiki-main"
	}

	payload := object{
		"datasetRef": datasetRef,
		"query":      req.Query,
		"topK":       req.TopK,
	}
	if req.MinimumScore != nil {
		payload["minimumScore"] = *req.MinimumScore
	}

	started := p.nowUTC()
	doc, outcome, err := c.doJSON(ctx, http.MethodPost, "/v1/retrieve", nil, payload)
	if err != nil {
		return kp.RetrieveResult{}, err
	}
	if doc == nil {
		return kp.RetrieveResult{}, kp.NewProviderError(outcome.errCode, outcome.summary)
	}
	rows, _ := doc["hits"].([]any)
	hits := make([]kp.RetrievalHit, 0, min(len(rows), req.TopK))
	docSet := make(map[string]struct{})
	for _, raw := range rows {
		if len(hits) >= req.TopK || len(hits) >= kp.MaxHitsPerRetrieve {
			break
		}
		item := obj(raw)
		docID := sanitizeSingleLine(str(item["documentId"]), 128)
		chunkID := sanitizeSingleLine(str(item["chunkId"]), 128)
		snippet := sanitizeMultiline(str(item["snippet"]), kp.MaxSnippetBytes)
		if !safeIDRe.MatchString(docID) || !safeIDRe.MatchString(chunkID) || snippet == "" {
			continue
		}
		title := sanitizeSingleLine(str(item["title"]), 256)
		if title == "" {
			title = docID
		}
		score, _ := parseFloat(item["score"])
		score = clampScore(score)
		if req.MinimumScore != nil && score < *req.MinimumScore {
			continue
		}
		docSet[docID] = struct{}{}
		srcVer := sanitizeSingleLine(str(item["sourceVersion"]), 128)
		contentHash := sanitizeSingleLine(str(item["contentHash"]), 128)
		meta := map[string]string{}
		if contentHash != "" {
			meta["contentDigest"] = contentHash
		}
		if heading := sanitizeSingleLine(str(item["heading"]), 256); heading != "" {
			meta["outlineHeading"] = heading
		}
		var loc *kp.HitLocation
		if sl, okS := parseOptionalInt(item["startLine"]); okS && sl >= 1 {
			el := sl
			if v, okE := parseOptionalInt(item["endLine"]); okE && v >= sl {
				el = v
			}
			loc = &kp.HitLocation{Kind: kp.LocationTextLines, StartLine: &sl, EndLine: &el}
		} else {
			loc = &kp.HitLocation{Kind: kp.LocationExternalChunk}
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
			Location:      loc,
			Metadata:      nonEmptyMeta(meta),
		})
	}
	return kp.RetrieveResult{
		ProviderType: "sag-wiki",
		DatasetRef:   datasetRef,
		Hits:         hits,
		Truncated:    len(rows) > len(hits),
		Metrics: &kp.RetrieveMetrics{
			DurationMS:   max(p.nowUTC().Sub(started).Milliseconds(), 0),
			SearchedDocs: len(docSet),
		},
	}, nil
}
