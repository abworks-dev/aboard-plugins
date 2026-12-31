package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

var (
	serviceID          = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	errServiceResponse = errors.New("invalid knowledge retrieval response")
)

// The Host owns the HTTPS connection, workspace scope and dataset grant.
// The input carries only the selected dataset, result limit and service body.
type retrievalInput struct {
	DatasetID    string `json:"datasetId"`
	Limit        int    `json:"limit"`
	ResponseJSON string `json:"responseJson"`
}

type retrievalOutput struct {
	DatasetID string `json:"datasetId"`
	HitsJSON  string `json:"hitsJson"`
}

// No revision is provided by these services. Never promote a hit to a citation.
type serviceHit struct {
	DocumentID string  `json:"documentId"`
	ChunkID    string  `json:"chunkId"`
	Title      string  `json:"title"`
	Snippet    string  `json:"snippet"`
	Score      float64 `json:"score"`
}

type object = map[string]any
type responseParser func(object, string) ([]serviceHit, error)

func handleRetrieval(parse responseParser) sdk.Handler {
	return func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var req retrievalInput
		if sdk.DecodeStrict(raw, &req) != nil || !serviceID.MatchString(req.DatasetID) ||
			req.Limit < 1 || req.Limit > 10 || len(req.ResponseJSON) > 100000 ||
			utf8.RuneCountInString(req.ResponseJSON) > sdk.SchemaMaxStringLength {
			return nil, errInvalidInput
		}
		// DecodeStrict rejects duplicate keys even inside vendor extensions.
		// Only the explicitly selected fields below make it into the output.
		var envelope object
		if sdk.DecodeStrict([]byte(req.ResponseJSON), &envelope) != nil ||
			!validScope(envelope, req.DatasetID) || envelope["status"] != nil {
			return nil, errServiceResponse
		}
		hits, err := parse(envelope, req.DatasetID)
		if err != nil {
			return nil, errServiceResponse
		}
		// Check the whole response, including any results beyond the display limit.
		seen := make(map[string]bool)
		titles := make(map[string]string)
		for _, hit := range hits {
			if seen[hit.ChunkID] || (titles[hit.DocumentID] != "" && titles[hit.DocumentID] != hit.Title) {
				return nil, errServiceResponse
			}
			seen[hit.ChunkID] = true
			titles[hit.DocumentID] = hit.Title
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Keep order and scores chosen by the upstream retriever. Avoid expanding
		// HTML characters sixfold inside the nested JSON string.
		var buf bytes.Buffer
		encoder := json.NewEncoder(&buf)
		encoder.SetEscapeHTML(false)
		if encoder.Encode(hits[:min(req.Limit, len(hits))]) != nil || utf8.RuneCount(buf.Bytes()) > sdk.SchemaMaxStringLength {
			return nil, errOutputLimit
		}
		return json.Marshal(retrievalOutput{DatasetID: req.DatasetID, HitsJSON: strings.TrimSuffix(buf.String(), "\n")})
	}
}

func validScope(record object, requested string) bool {
	if record == nil || record["error"] != nil || record["errors"] != nil {
		return false
	}
	for _, key := range []string{"dataset_id", "datasetId", "kb_id"} {
		if datasetID, ok := record[key]; ok && datasetID != requested {
			return false
		}
	}
	if v, ok := record["dataset_ids"]; ok {
		ids, valid := v.([]any)
		if !valid || len(ids) != 1 || ids[0] != requested {
			return false
		}
	}
	return true
}

func difyRecords(envelope object, dataset string) ([]serviceHit, error) {
	// Dify scopes an internal knowledge base by path. It normally omits the
	// dataset ID. Any additional identity returned must agree with that path.
	records, ok := envelope["records"].([]any)
	if !ok || envelope["code"] != nil || envelope["message"] != nil || envelope["data"] != nil {
		return nil, errServiceResponse
	}
	hits := make([]serviceHit, 0, len(records))
	for _, raw := range records {
		record, _ := raw.(object)
		segment, _ := record["segment"].(object)
		doc, _ := segment["document"].(object)
		if !validScope(record, dataset) || !validScope(segment, dataset) || !validScope(doc, dataset) {
			return nil, errServiceResponse
		}
		if enabled, ok := segment["enabled"]; ok && enabled != true {
			return nil, errServiceResponse
		}
		if status, ok := segment["status"]; ok && status != "completed" {
			return nil, errServiceResponse
		}
		documentID, present := segment["document_id"]
		if !present {
			documentID = doc["id"]
		}
		if id, ok := doc["id"]; ok && (textField(id) == "" || textField(id) != textField(documentID)) {
			return nil, errServiceResponse
		}
		hit, err := newServiceHit(documentID, segment["id"], doc["name"], segment["content"], record["score"])
		if err != nil {
			return nil, err
		}
		hits = append(hits, hit)
	}
	return hits, nil
}

func ragflowChunks(envelope object, dataset string) ([]serviceHit, error) {
	// RAGFlow can represent an upstream error with HTTP 200 and a nonzero code.
	data, _ := envelope["data"].(object)
	chunks, ok := data["chunks"].([]any)
	if !ok || envelope["code"] != json.Number("0") || envelope["records"] != nil || !validScope(data, dataset) {
		return nil, errServiceResponse
	}
	if msg, ok := envelope["message"]; ok && msg != "" && msg != "success" {
		return nil, errServiceResponse
	}
	hits := make([]serviceHit, 0, len(chunks))
	for _, raw := range chunks {
		chunk, _ := raw.(object)
		if !validScope(chunk, dataset) || chunk["dataset_id"] != dataset {
			return nil, errServiceResponse
		}
		hit, err := newServiceHit(chunk["document_id"], chunk["id"], chunk["document_keyword"], chunk["content"], chunk["similarity"])
		if err != nil {
			return nil, err
		}
		hits = append(hits, hit)
	}
	return hits, nil
}

func textField(value any) string {
	s, _ := value.(string)
	return s
}

func newServiceHit(document, chunk, name, content, rawScore any) (serviceHit, error) {
	n, ok := rawScore.(json.Number)
	score, err := n.Float64()
	hit := serviceHit{
		DocumentID: textField(document), ChunkID: textField(chunk), Score: score,
		Title: boundedText(name, 256), Snippet: boundedText(content, 2048),
	}
	if !ok || err != nil || score < 0 || score > 1 || !serviceID.MatchString(hit.DocumentID) ||
		!serviceID.MatchString(hit.ChunkID) || hit.Title == "" || hit.Snippet == "" {
		return serviceHit{}, errServiceResponse
	}
	return hit, nil
}

func boundedText(value any, limit int) string {
	text := strings.TrimSpace(textField(value))
	for i, r := range text {
		if limit == 0 {
			return strings.TrimSpace(text[:i])
		}
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return ""
		}
		limit--
	}
	return text
}
