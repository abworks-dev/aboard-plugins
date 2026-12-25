package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

var (
	ErrInvalidInput = errors.New("invalid external workflow input")
	ErrUnavailable  = errors.New("external workflow unavailable")
	ErrVersion      = errors.New("external workflow publication changed")
	ErrUnknown      = errors.New("external workflow outcome unknown")
	ErrPending      = errors.New("external workflow still running")
	ErrFailed       = errors.New("external workflow execution failed")
)

var (
	identifierRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	operationIDRe = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
)

// N8nPublication identifies a Host-approved n8n workflow publication.
type N8nPublication struct {
	BaseURL     string
	WorkflowID  string
	VersionID   string
	WebhookPath string
	ResultNode  string
}

type OrderInput struct {
	Quantity       int64 `json:"quantity"`
	UnitPriceCents int64 `json:"unitPriceCents"`
	DiscountCents  int64 `json:"discountCents"`
}

func (in OrderInput) Valid() bool {
	return in.Quantity > 0 && in.Quantity <= 10000 &&
		in.UnitPriceCents > 0 && in.UnitPriceCents <= 100000000 &&
		in.DiscountCents >= 0 && in.DiscountCents <= in.Quantity*in.UnitPriceCents
}

type OrderDraft struct {
	OperationID string `json:"operationId"`
	AmountCents int64  `json:"amountCents"`
}

type publicationStatus struct {
	Active         bool
	VersionMatched bool
	Valid          bool
}

type N8n struct {
	publication N8nPublication
	base        *url.URL
	key         string
	webhookKey  string
	client      *http.Client
}

// NewProtectedN8n validates coordinates and origin security boundaries.
// Non-loopback deployments require HTTPS and a non-empty webhookKey distinct
// from apiKey; literal loopback IPs (127.0.0.1 / ::1) may use HTTP and may
// omit webhookKey for local testing compatibility.
func NewProtectedN8n(pub N8nPublication, key, webhookKey string) (*N8n, error) {
	if len(pub.BaseURL) > 2048 || strings.ContainsAny(pub.BaseURL, "\r\n\t #") {
		return nil, ErrInvalidInput
	}
	if key == "" || len(key) > 4096 || strings.ContainsAny(key, "\r\n") {
		return nil, ErrInvalidInput
	}
	if len(webhookKey) > 4096 || strings.ContainsAny(webhookKey, "\r\n") || key == webhookKey {
		return nil, ErrInvalidInput
	}
	if webhookKey != "" && strings.TrimSpace(webhookKey) == "" {
		return nil, ErrInvalidInput
	}
	u, err := url.Parse(pub.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || u.RawPath != "" {
		return nil, ErrInvalidInput
	}
	ip := net.ParseIP(u.Hostname())
	isLoopback := ip != nil && ip.IsLoopback()
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopback) {
		return nil, ErrInvalidInput
	}
	if !isLoopback && strings.TrimSpace(webhookKey) == "" {
		return nil, ErrInvalidInput
	}
	if strings.Contains(u.Path, "//") {
		return nil, ErrInvalidInput
	}
	for _, part := range strings.Split(strings.Trim(u.Path, "/"), "/") {
		if part != "" && !identifierRe.MatchString(part) {
			return nil, ErrInvalidInput
		}
	}
	if !identifierRe.MatchString(pub.WorkflowID) || !identifierRe.MatchString(pub.VersionID) || !identifierRe.MatchString(pub.WebhookPath) {
		return nil, ErrInvalidInput
	}
	if strings.TrimSpace(pub.ResultNode) == "" || len(pub.ResultNode) > 128 || strings.ContainsAny(pub.ResultNode, "\r\n\x00") {
		return nil, ErrInvalidInput
	}
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		DisableKeepAlives:     true,
	}
	return &N8n{
		publication: pub,
		base:        u,
		key:         key,
		webhookKey:  webhookKey,
		client: &http.Client{
			Transport: tr,
			Timeout:   20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (n *N8n) request(ctx context.Context, method, route string, body io.Reader, api bool, out any) error {
	u := *n.base
	u.Path = strings.TrimRight(u.Path, "/") + route
	maxBytes := 64 << 10
	if api {
		maxBytes = 1 << 20
		if strings.HasPrefix(route, "/api/v1/executions/") {
			u.RawQuery = "includeData=true"
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return ErrUnavailable
	}
	req.Header.Set("Accept", "application/json")
	if api {
		req.Header.Set("X-N8N-API-KEY", n.key)
	} else if n.webhookKey != "" {
		req.Header.Set("X-Aboard-Webhook-Key", n.webhookKey)
	}
	if body != nil {
		req.GetBody = nil
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := n.client.Do(req)
	if err != nil {
		return ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ErrUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil || validateBoundedJSON(raw, maxBytes, nil) != nil || json.Unmarshal(raw, out) != nil {
		return ErrUnavailable
	}
	return nil
}

func (n *N8n) inspectPublication(ctx context.Context) (publicationStatus, error) {
	var record struct {
		ID              string `json:"id"`
		Active          bool   `json:"active"`
		ActiveVersionID string `json:"activeVersionId"`
		ActiveVersion   struct {
			Version string `json:"versionId"`
			Nodes   []struct {
				Name       string
				Type       string
				Disabled   bool
				Parameters struct {
					Path           any
					HTTPMethod     any
					Authentication any
				}
			} `json:"nodes"`
		} `json:"activeVersion"`
	}
	if err := n.request(ctx, http.MethodGet, "/api/v1/workflows/"+n.publication.WorkflowID, nil, true, &record); err != nil {
		return publicationStatus{}, err
	}
	versionMatched := record.ID == n.publication.WorkflowID &&
		record.ActiveVersionID == n.publication.VersionID &&
		record.ActiveVersion.Version == record.ActiveVersionID

	var hook, result bool
	for _, node := range record.ActiveVersion.Nodes {
		if node.Disabled {
			continue
		}
		if node.Name == n.publication.ResultNode {
			result = true
		}
		if node.Type == "n8n-nodes-base.webhook" && node.Parameters.Path == n.publication.WebhookPath && node.Parameters.HTTPMethod == "POST" {
			auth := node.Parameters.Authentication
			if n.webhookKey != "" {
				hook = auth == "headerAuth"
			} else {
				hook = auth == nil || auth == "none"
			}
		}
	}
	status := publicationStatus{
		Active:         record.Active,
		VersionMatched: versionMatched,
		Valid:          record.Active && versionMatched && hook && result,
	}
	if !status.Valid {
		return status, ErrVersion
	}
	return status, nil
}

func (n *N8n) Dispatch(ctx context.Context, operation string, input OrderInput) (string, error) {
	if !operationIDRe.MatchString(operation) || !input.Valid() {
		return "", ErrInvalidInput
	}
	if _, err := n.inspectPublication(ctx); err != nil {
		return "", err
	}
	payload, err := json.Marshal(struct {
		OperationID string `json:"operationId"`
		OrderInput
	}{operation, input})
	if err != nil {
		return "", ErrUnavailable
	}
	var reply struct {
		OperationID string `json:"operationId"`
		ExecutionID string `json:"executionId"`
	}
	if err := n.request(ctx, http.MethodPost, "/webhook/"+n.publication.WebhookPath, bytes.NewReader(payload), false, &reply); err != nil || reply.OperationID != operation || !identifierRe.MatchString(reply.ExecutionID) {
		return "", ErrUnknown
	}
	return reply.ExecutionID, nil
}

func (n *N8n) Lookup(ctx context.Context, operation, execution string, input OrderInput) (OrderDraft, error) {
	if !operationIDRe.MatchString(operation) || !identifierRe.MatchString(execution) || !input.Valid() {
		return OrderDraft{}, ErrInvalidInput
	}
	var record struct {
		ID                string `json:"id"`
		WorkflowID        string `json:"workflowId"`
		Status            string `json:"status"`
		WorkflowVersionID string `json:"workflowVersionId"`
		Data              struct {
			ResultData struct {
				RunData map[string][]struct {
					Data struct {
						Main [][]struct {
							JSON json.RawMessage `json:"json"`
						} `json:"main"`
					} `json:"data"`
				} `json:"runData"`
			} `json:"resultData"`
		} `json:"data"`
	}
	if err := n.request(ctx, http.MethodGet, "/api/v1/executions/"+execution, nil, true, &record); err != nil {
		return OrderDraft{}, ErrUnknown
	}
	if record.ID != execution || record.WorkflowID != n.publication.WorkflowID || record.WorkflowVersionID != n.publication.VersionID {
		return OrderDraft{}, ErrUnknown
	}
	switch record.Status {
	case "new", "running", "waiting":
		return OrderDraft{}, ErrPending
	case "error", "canceled", "crashed":
		return OrderDraft{}, ErrFailed
	case "success":
	default:
		return OrderDraft{}, ErrUnknown
	}
	nodes := record.Data.ResultData.RunData[n.publication.ResultNode]
	if len(nodes) != 1 || len(nodes[0].Data.Main) != 1 || len(nodes[0].Data.Main[0]) != 1 {
		return OrderDraft{}, ErrUnknown
	}
	var result struct {
		OperationID string `json:"operationId"`
		AmountCents *int64 `json:"amountCents"`
	}
	data := nodes[0].Data.Main[0][0].JSON
	expectedAmount := input.Quantity*input.UnitPriceCents - input.DiscountCents
	if validateBoundedJSON(data, 4096, func(key string) bool { return key == "operationId" || key == "amountCents" }) != nil ||
		json.Unmarshal(data, &result) != nil ||
		result.OperationID != operation ||
		result.AmountCents == nil ||
		*result.AmountCents != expectedAmount {
		return OrderDraft{}, ErrUnknown
	}
	return OrderDraft{OperationID: operation, AmountCents: *result.AmountCents}, nil
}

// validateBoundedJSON mirrors Host's strict JSON boundary: enforces UTF-8
// without BOM, rejects NUL and unpaired UTF-16 surrogates, enforces depth and
// byte limits, rejects duplicate decoded keys at every nesting level, rejects
// trailing tokens, and optionally allowlists root object keys.
func validateBoundedJSON(data []byte, maxBytes int, acceptField func(string) bool) error {
	if len(data) == 0 || len(data) > maxBytes {
		return errors.New("JSON exceeds byte limit")
	}
	if !utf8.Valid(data) || bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}) {
		return errors.New("JSON must be UTF-8 without BOM")
	}
	if err := checkJSONEscapes(data); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := walkJSONValue(dec, 0, acceptField); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON data")
	}
	return nil
}

func checkJSONEscapes(p []byte) error {
	inside := false
	for i := 0; i < len(p); i++ {
		if p[i] == 0 {
			return errors.New("NUL rejected")
		}
		if p[i] == '"' {
			inside = !inside
			continue
		}
		if !inside || p[i] != '\\' {
			continue
		}
		i++
		if i >= len(p) {
			return errors.New("incomplete escape")
		}
		if p[i] != 'u' {
			continue
		}
		if i+4 >= len(p) {
			return errors.New("incomplete unicode escape")
		}
		u, err := strconv.ParseUint(string(p[i+1:i+5]), 16, 16)
		if err != nil || u == 0 || (u >= 0xdc00 && u <= 0xdfff) {
			return errors.New("invalid unicode escape")
		}
		i += 4
		if u >= 0xd800 && u <= 0xdbff {
			if i+6 >= len(p) || p[i+1] != '\\' || p[i+2] != 'u' {
				return errors.New("unpaired high surrogate")
			}
			lo, err := strconv.ParseUint(string(p[i+3:i+7]), 16, 16)
			if err != nil || lo < 0xdc00 || lo > 0xdfff {
				return errors.New("unpaired high surrogate")
			}
			i += 6
		}
	}
	return nil
}

func walkJSONValue(dec *json.Decoder, depth int, acceptField func(string) bool) error {
	if depth > 128 {
		return errors.New("JSON nesting too deep")
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if acceptField != nil && (!ok || delim != '{') {
		return errors.New("JSON root must be an object")
	}
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]struct{}{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := kt.(string)
			if !ok {
				return errors.New("invalid object key")
			}
			if acceptField != nil && !acceptField(key) {
				return errors.New("unexpected JSON field")
			}
			if _, dup := seen[key]; dup {
				return errors.New("duplicate decoded JSON key")
			}
			seen[key] = struct{}{}
			if err := walkJSONValue(dec, depth+1, nil); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return errors.New("invalid object end")
		}
	case '[':
		for dec.More() {
			if err := walkJSONValue(dec, depth+1, nil); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return errors.New("invalid array end")
		}
	default:
		return errors.New("unexpected JSON delimiter")
	}
	return nil
}

type coordinateInput struct {
	BaseURL     *string `json:"baseUrl"`
	WorkflowID  *string `json:"workflowId"`
	VersionID   *string `json:"versionId"`
	WebhookPath *string `json:"webhookPath"`
	ResultNode  *string `json:"resultNode"`
	APIKey      *string `json:"apiKey"`
	WebhookKey  *string `json:"webhookKey"`
}

func (c coordinateInput) buildClient() (*N8n, error) {
	if c.BaseURL == nil || c.WorkflowID == nil || c.VersionID == nil || c.WebhookPath == nil || c.ResultNode == nil || c.APIKey == nil || c.WebhookKey == nil {
		return nil, ErrInvalidInput
	}
	return NewProtectedN8n(N8nPublication{
		BaseURL:     *c.BaseURL,
		WorkflowID:  *c.WorkflowID,
		VersionID:   *c.VersionID,
		WebhookPath: *c.WebhookPath,
		ResultNode:  *c.ResultNode,
	}, *c.APIKey, *c.WebhookKey)
}

type checkPublicationOutput struct {
	Outcome        string `json:"outcome"`
	Active         bool   `json:"active"`
	VersionMatched bool   `json:"versionMatched"`
}

func handleCheckPublication(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req coordinateInput
	if err := sdk.DecodeStrict(input, &req); err != nil {
		return nil, ErrInvalidInput
	}
	client, err := req.buildClient()
	if err != nil {
		return nil, err
	}
	status, err := client.inspectPublication(ctx)
	switch {
	case err == nil:
		return json.Marshal(checkPublicationOutput{
			Outcome:        "ok",
			Active:         status.Active,
			VersionMatched: status.VersionMatched,
		})
	case errors.Is(err, ErrVersion):
		return json.Marshal(checkPublicationOutput{
			Outcome:        "version_drift",
			Active:         status.Active,
			VersionMatched: status.VersionMatched,
		})
	default:
		return json.Marshal(checkPublicationOutput{
			Outcome:        "unavailable",
			Active:         false,
			VersionMatched: false,
		})
	}
}

type dispatchOrderOutput struct {
	Outcome     string `json:"outcome"`
	ExecutionID string `json:"executionId"`
}

func handleDispatchOrder(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req struct {
		coordinateInput
		OperationID    *string `json:"operationId"`
		Quantity       *int64  `json:"quantity"`
		UnitPriceCents *int64  `json:"unitPriceCents"`
		DiscountCents  *int64  `json:"discountCents"`
	}
	if err := sdk.DecodeStrict(input, &req); err != nil || req.OperationID == nil || req.Quantity == nil || req.UnitPriceCents == nil || req.DiscountCents == nil {
		return nil, ErrInvalidInput
	}
	client, err := req.buildClient()
	if err != nil {
		return nil, err
	}
	order := OrderInput{
		Quantity:       *req.Quantity,
		UnitPriceCents: *req.UnitPriceCents,
		DiscountCents:  *req.DiscountCents,
	}
	if !operationIDRe.MatchString(*req.OperationID) || !order.Valid() {
		return nil, ErrInvalidInput
	}
	execID, err := client.Dispatch(ctx, *req.OperationID, order)
	switch {
	case err == nil:
		return json.Marshal(dispatchOrderOutput{Outcome: "dispatched", ExecutionID: execID})
	case errors.Is(err, ErrVersion):
		return json.Marshal(dispatchOrderOutput{Outcome: "version_drift", ExecutionID: ""})
	case errors.Is(err, ErrUnavailable):
		return json.Marshal(dispatchOrderOutput{Outcome: "unavailable", ExecutionID: ""})
	default:
		return json.Marshal(dispatchOrderOutput{Outcome: "unknown", ExecutionID: ""})
	}
}

type lookupOrderOutput struct {
	Outcome         string `json:"outcome"`
	OperationID     string `json:"operationId"`
	AmountCents     int64  `json:"amountCents"`
	FormattedAmount string `json:"formattedAmount"`
}

func handleLookupOrder(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req struct {
		coordinateInput
		OperationID    *string `json:"operationId"`
		ExecutionID    *string `json:"executionId"`
		Quantity       *int64  `json:"quantity"`
		UnitPriceCents *int64  `json:"unitPriceCents"`
		DiscountCents  *int64  `json:"discountCents"`
	}
	if err := sdk.DecodeStrict(input, &req); err != nil || req.OperationID == nil || req.ExecutionID == nil || req.Quantity == nil || req.UnitPriceCents == nil || req.DiscountCents == nil {
		return nil, ErrInvalidInput
	}
	client, err := req.buildClient()
	if err != nil {
		return nil, err
	}
	order := OrderInput{
		Quantity:       *req.Quantity,
		UnitPriceCents: *req.UnitPriceCents,
		DiscountCents:  *req.DiscountCents,
	}
	if !operationIDRe.MatchString(*req.OperationID) || !identifierRe.MatchString(*req.ExecutionID) || !order.Valid() {
		return nil, ErrInvalidInput
	}
	draft, err := client.Lookup(ctx, *req.OperationID, *req.ExecutionID, order)
	switch {
	case err == nil:
		return json.Marshal(lookupOrderOutput{
			Outcome:         "ready",
			OperationID:     draft.OperationID,
			AmountCents:     draft.AmountCents,
			FormattedAmount: fmt.Sprintf("应付金额 %d.%02d 元", draft.AmountCents/100, draft.AmountCents%100),
		})
	case errors.Is(err, ErrPending):
		return json.Marshal(lookupOrderOutput{Outcome: "pending"})
	case errors.Is(err, ErrFailed):
		return json.Marshal(lookupOrderOutput{Outcome: "failed"})
	default:
		return json.Marshal(lookupOrderOutput{Outcome: "unknown"})
	}
}
