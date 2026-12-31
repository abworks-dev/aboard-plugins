package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/egress"
)

var (
	identifierRe     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	idempotencyKeyRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{8,128}$`)
	headerNameRe     = regexp.MustCompile(`^[A-Za-z0-9-]{1,128}$`)
	pathSegmentRe    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

	allowedExactHeadersList = []string{
		"X-Correlation-Id",
		"X-Event-Id",
		"X-Event-Type",
		"X-Request-Id",
		"X-Source-System",
		"X-Tenant-Id",
		"X-Trace-Id",
		"X-Workspace-Id",
		"traceparent",
		"tracestate",
	}
	allowedHeaderPrefixesList = []string{
		"X-Custom-",
		"X-Webhook-",
		"X-Aboard-",
	}

	allowedExactHeaders = map[string]bool{
		"x-request-id":     true,
		"x-correlation-id": true,
		"x-trace-id":       true,
		"x-tenant-id":      true,
		"x-workspace-id":   true,
		"x-source-system":  true,
		"x-event-type":     true,
		"x-event-id":       true,
		"traceparent":      true,
		"tracestate":       true,
	}
	allowedHeaderPrefixesLower = []string{
		"x-custom-",
		"x-webhook-",
		"x-aboard-",
	}
	reservedHeaders = map[string]bool{
		"x-n8n-api-key":        true,
		"x-aboard-webhook-key": true,
		"idempotency-key":      true,
		"authorization":        true,
		"proxy-authorization":  true,
		"cookie":               true,
		"set-cookie":           true,
		"host":                 true,
		"content-type":         true,
		"content-length":       true,
		"transfer-encoding":    true,
		"connection":           true,
		"accept":               true,
	}
)

type n8nClient struct {
	egress     *egress.Client
	apiKey     string
	webhookKey string
	secrets    map[string]string
}

func (p *n8nProvider) newClient(rawConfig json.RawMessage, secrets map[string]string, proxyURL string, requireWebhookKey bool) (*n8nClient, error) {
	var cfg n8nConfig
	if err := wp.DecodeStrictWithLimit(rawConfig, &cfg, maxAdapterFrameBytes); err != nil {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "invalid n8n connection config")
	}
	apiKey := secrets["apiKey"]
	webhookKey := secrets["webhookKey"]
	if !validSecretValue(apiKey) {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "invalid or missing n8n apiKey")
	}
	if webhookKey != "" && !validSecretValue(webhookKey) {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "invalid n8n webhookKey")
	}
	if webhookKey != "" && apiKey == webhookKey {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "apiKey and webhookKey must be distinct")
	}

	baseURL := strings.TrimSpace(cfg.BaseURL)
	parsed, isLoopback, err := egress.ParseEndpointURL(baseURL, cfg.AllowLoopbackHTTP)
	if err != nil {
		if errors.Is(err, egress.ErrSSRFBlocked) {
			return nil, wp.NewProviderError(wp.CodeSSRFBlocked, "target n8n endpoint is blocked by SSRF boundary")
		}
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "invalid n8n baseUrl")
	}
	if hasAPIV1Suffix(parsed.Path) {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "n8n baseUrl must not end with /api/v1")
	}
	if requireWebhookKey && !isLoopback && strings.TrimSpace(webhookKey) == "" {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "non-loopback webhook trigger requires a non-empty webhookKey distinct from apiKey")
	}

	ec, err := egress.NewClient(egress.Config{
		BaseURL:           baseURL,
		AllowLoopbackHTTP: cfg.AllowLoopbackHTTP,
		ProxyURL:          proxyURL,
		Timeout:           25 * time.Second,
		Secrets:           secrets,
		LookupNetIP:       p.lookupNetIP,
		DialRaw:           p.dialRaw,
	})
	if err != nil {
		if errors.Is(err, egress.ErrSSRFBlocked) {
			return nil, wp.NewProviderError(wp.CodeSSRFBlocked, "target n8n endpoint is blocked by SSRF boundary")
		}
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "cannot initialize n8n egress client")
	}

	return &n8nClient{
		egress:     ec,
		apiKey:     apiKey,
		webhookKey: webhookKey,
		secrets:    secrets,
	}, nil
}

func (c *n8nClient) redactText(raw string) string {
	return c.egress.RedactText(raw, wp.MaxErrorMsgBytes)
}

func (c *n8nClient) doRequest(
	ctx context.Context,
	method string,
	route string,
	rawQuery string,
	body []byte,
	api bool,
	extraHeaders []wp.HeaderKV,
	maxRespBytes int64,
) (int, http.Header, []byte, error) {
	var q url.Values
	if rawQuery != "" {
		q, _ = url.ParseQuery(rawQuery)
	}
	endpoint := c.egress.EndpointURL(route, q)

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if api {
		req.Header.Set("X-N8N-API-KEY", c.apiKey)
	} else if c.webhookKey != "" {
		req.Header.Set("X-Aboard-Webhook-Key", c.webhookKey)
	}
	if body != nil {
		req.GetBody = nil // Never allow automatic replay of mutating requests.
		req.Header.Set("Content-Type", "application/json")
	}
	for _, h := range extraHeaders {
		req.Header.Set(h.Name, h.Value)
	}

	resp, err := c.egress.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	raw, readErr := c.egress.ReadBody(resp, maxRespBytes)
	if readErr != nil {
		return resp.StatusCode, resp.Header, nil, readErr
	}
	return resp.StatusCode, resp.Header, raw, nil
}

type n8nWorkflowNodeWire struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Disabled   bool   `json:"disabled"`
	Parameters struct {
		Path           any `json:"path"`
		HTTPMethod     any `json:"httpMethod"`
		Authentication any `json:"authentication"`
	} `json:"parameters"`
}

func (p *n8nProvider) GetWorkflow(ctx context.Context, req wp.GetWorkflowRequest) (wp.WorkflowDetail, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL, false)
	if err != nil {
		return wp.WorkflowDetail{}, err
	}
	return c.getWorkflow(ctx, req.WorkflowRef, req.ExpectedVersion)
}

func (c *n8nClient) getWorkflow(ctx context.Context, workflowID, expectedVersion string) (wp.WorkflowDetail, error) {
	if !validRemoteID(workflowID) {
		return wp.WorkflowDetail{}, wp.NewProviderError(wp.CodeInvalidInput, "invalid n8n workflowRef")
	}
	if expectedVersion != "" && !validRemoteID(expectedVersion) {
		return wp.WorkflowDetail{}, wp.NewProviderError(wp.CodeInvalidInput, "invalid expectedVersion")
	}

	status, _, raw, err := c.doRequest(ctx, http.MethodGet, "/api/v1/workflows/"+workflowID, "", nil, true, nil, maxAPIResponseBytes)
	if err != nil {
		if errors.Is(err, egress.ErrSSRFBlocked) {
			return wp.WorkflowDetail{}, wp.NewProviderError(wp.CodeSSRFBlocked, "target n8n endpoint is blocked by SSRF boundary")
		}
		return wp.WorkflowDetail{}, wp.NewProviderError(wp.CodeUnavailable, "n8n workflow inspection request failed")
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return wp.WorkflowDetail{}, wp.NewProviderError(wp.CodeAuthFailed, c.redactText(fmt.Sprintf("n8n rejected authentication (HTTP %d)", status)))
	}
	if status == http.StatusNotFound {
		return wp.WorkflowDetail{}, wp.NewProviderError(wp.CodeNotFound, "n8n workflow not found")
	}
	if status < 200 || status >= 300 {
		return wp.WorkflowDetail{}, wp.NewProviderError(wp.CodeUnavailable, c.redactText(fmt.Sprintf("n8n workflow API returned HTTP %d: %s", status, extractErrorSnippet(raw))))
	}
	if err := validateCanonicalJSON(raw, maxAPIResponseBytes); err != nil {
		return wp.WorkflowDetail{}, wp.NewProviderError(wp.CodeUnavailable, "n8n workflow API returned invalid or non-canonical JSON")
	}

	var record struct {
		ID              string                `json:"id"`
		Name            string                `json:"name"`
		Active          bool                  `json:"active"`
		VersionID       string                `json:"versionId"`
		ActiveVersionID string                `json:"activeVersionId"`
		UpdatedAt       string                `json:"updatedAt"`
		Nodes           []n8nWorkflowNodeWire `json:"nodes"`
		ActiveVersion   *struct {
			VersionID string                `json:"versionId"`
			Nodes     []n8nWorkflowNodeWire `json:"nodes"`
		} `json:"activeVersion"`
	}
	if err := json.Unmarshal(raw, &record); err != nil || record.ID != workflowID {
		return wp.WorkflowDetail{}, wp.NewProviderError(wp.CodeUnavailable, "n8n workflow API response did not match requested workflowRef")
	}

	effectiveVersion := record.ActiveVersionID
	if effectiveVersion == "" && record.ActiveVersion != nil {
		effectiveVersion = record.ActiveVersion.VersionID
	}
	if effectiveVersion == "" {
		effectiveVersion = record.VersionID
	}
	if record.ActiveVersion != nil && record.ActiveVersionID != "" && record.ActiveVersion.VersionID != "" &&
		record.ActiveVersion.VersionID != record.ActiveVersionID {
		// Conflicting published version metadata -> treat as drift.
		effectiveVersion = ""
	}

	nodes := record.Nodes
	if record.ActiveVersion != nil && len(record.ActiveVersion.Nodes) > 0 {
		nodes = record.ActiveVersion.Nodes
	}

	triggers := make([]wp.WorkflowTrigger, 0)
	for _, node := range nodes {
		if node.Disabled || node.Type != "n8n-nodes-base.webhook" {
			continue
		}
		pathStr, _ := node.Parameters.Path.(string)
		pathStr = strings.TrimPrefix(strings.TrimSpace(pathStr), "/")
		if pathStr == "" {
			continue
		}
		methodStr, _ := node.Parameters.HTTPMethod.(string)
		methodStr = strings.ToUpper(strings.TrimSpace(methodStr))
		switch methodStr {
		case "GET", "POST", "PUT", "PATCH", "DELETE":
		default:
			methodStr = http.MethodGet
		}
		authStr, _ := node.Parameters.Authentication.(string)
		authStr = sanitizeSingleLine(authStr, 64)
		if authStr == "" {
			authStr = "none"
		}
		nodeName := sanitizeSingleLine(node.Name, 160)
		if nodeName == "" {
			nodeName = "Webhook"
		}
		triggers = append(triggers, wp.WorkflowTrigger{
			Name:       nodeName,
			Kind:       "webhook",
			Path:       sanitizeSingleLine(pathStr, 256),
			HTTPMethod: methodStr,
			AuthMode:   authStr,
		})
	}
	slices.SortFunc(triggers, func(a, b wp.WorkflowTrigger) int {
		if a.Path != b.Path {
			return strings.Compare(a.Path, b.Path)
		}
		return strings.Compare(a.Name, b.Name)
	})
	if len(triggers) > wp.MaxTriggersPerWorkflow {
		triggers = triggers[:wp.MaxTriggersPerWorkflow]
	}

	name := sanitizeSingleLine(record.Name, 256)
	if name == "" {
		name = record.ID
	}
	active := record.Active
	versionMatched := true
	if expectedVersion != "" {
		versionMatched = record.Active && effectiveVersion != "" && effectiveVersion == expectedVersion
	}

	return wp.WorkflowDetail{
		WorkflowRef:    record.ID,
		Name:           name,
		Version:        sanitizeSingleLine(effectiveVersion, 128),
		VersionMatched: versionMatched,
		Active:         &active,
		NodeCount:      len(nodes),
		UpdatedAt:      normalizeRFC3339(record.UpdatedAt),
		Triggers:       triggers,
	}, nil
}

func (p *n8nProvider) GetInputSchema(ctx context.Context, req wp.GetInputSchemaRequest) (wp.InputSchemaResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL, false)
	if err != nil {
		return wp.InputSchemaResult{}, err
	}
	wf, err := c.getWorkflow(ctx, req.WorkflowRef, req.VersionPin)
	if err != nil {
		return wp.InputSchemaResult{}, err
	}
	return wp.InputSchemaResult{
		WorkflowRef: wf.WorkflowRef,
		Version:     wf.Version,
		Mode:        wp.InputSchemaFreeform,
		FreeformHint: &wp.FreeformHint{
			Description:           "向选定的 n8n 生产 Webhook 提交 JSON 对象载荷，可按需附带白名单请求头。",
			SamplePayload:         json.RawMessage(`{"event":"aboard.trigger","data":{}}`),
			AllowedHeaders:        slices.Clone(allowedExactHeadersList),
			AllowedHeaderPrefixes: slices.Clone(allowedHeaderPrefixesList),
			Triggers:              wf.Triggers,
		},
		DispatchModes: []wp.DispatchMode{wp.DispatchAsync},
	}, nil
}

func (p *n8nProvider) StartRun(ctx context.Context, req wp.StartRunRequest) (wp.RunReceipt, error) {
	if req.Mode != wp.DispatchAsync {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "n8n supports async webhook dispatch mode only")
	}
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL, true)
	if err != nil {
		return wp.RunReceipt{}, err
	}
	if !idempotencyKeyRe.MatchString(req.IdempotencyKey) {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "idempotencyKey must be 8..128 safe identifier characters")
	}
	cleanHeaders, err := validateCustomHeaders(req.Headers)
	if err != nil {
		return wp.RunReceipt{}, err
	}

	var payloadObj map[string]any
	if err := wp.DecodeStrictWithLimit(req.Inputs, &payloadObj, maxPayloadBytes); err != nil || payloadObj == nil {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "inputs must be a valid JSON object")
	}
	payloadBytes, err := json.Marshal(payloadObj)
	if err != nil || len(payloadBytes) > maxPayloadBytes {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "encoded webhook payload exceeds size limit")
	}

	method := strings.ToUpper(strings.TrimSpace(req.HTTPMethod))
	if method != "" && method != http.MethodPost && method != http.MethodPut {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "httpMethod must be POST or PUT")
	}

	// Pre-dispatch workflow inspection verifies active state, versionPin, and webhook binding.
	wf, err := c.getWorkflow(ctx, req.WorkflowRef, req.VersionPin)
	if err != nil {
		return wp.RunReceipt{}, err
	}

	triggerPath := strings.TrimSpace(req.TriggerPath)
	if triggerPath == "" {
		var candidates []wp.WorkflowTrigger
		for _, tr := range wf.Triggers {
			if tr.HTTPMethod != http.MethodPost && tr.HTTPMethod != http.MethodPut {
				continue
			}
			if method != "" && tr.HTTPMethod != method {
				continue
			}
			candidates = append(candidates, tr)
		}
		if len(candidates) != 1 {
			return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "triggerPath is required when workflow does not have a single POST/PUT webhook trigger")
		}
		triggerPath = candidates[0].Path
		if method == "" {
			method = candidates[0].HTTPMethod
		}
	}
	if method == "" {
		method = http.MethodPost
	}

	cleanPath, err := validateWebhookPath(triggerPath)
	if err != nil {
		return wp.RunReceipt{}, err
	}

	hookMatched := false
	for _, tr := range wf.Triggers {
		if tr.Path != cleanPath || tr.HTTPMethod != method {
			continue
		}
		if c.webhookKey != "" {
			if tr.AuthMode == "headerAuth" {
				hookMatched = true
				break
			}
		} else if tr.AuthMode == "none" || tr.AuthMode == "" {
			hookMatched = true
			break
		}
	}
	isActive := wf.Active != nil && *wf.Active
	if !wf.VersionMatched || !isActive || !hookMatched {
		msg := "workflow version, active state, or webhook authentication drifted before dispatch"
		return wp.RunReceipt{
			Status:       wp.StatusFailed,
			WorkflowRef:  wf.WorkflowRef,
			Version:      wf.Version,
			ErrorCode:    wp.CodeVersionDrift,
			ErrorSummary: msg,
			Retryable:    false,
			Investigation: &wp.InvestigationReceipt{
				OperationID:    req.OperationID,
				IdempotencyKey: req.IdempotencyKey,
				Outcome:        "version_drift",
				Summary:        msg,
				CheckedAt:      p.nowUTC().Format(time.RFC3339),
			},
		}, nil
	}

	reqHeaders := make([]wp.HeaderKV, 0, len(cleanHeaders)+1)
	reqHeaders = append(reqHeaders, wp.HeaderKV{Name: "Idempotency-Key", Value: req.IdempotencyKey})
	reqHeaders = append(reqHeaders, cleanHeaders...)

	status, respHeader, raw, reqErr := c.doRequest(ctx, method, "/webhook/"+cleanPath, "", payloadBytes, false, reqHeaders, maxWebhookResponseBytes)
	if reqErr != nil {
		if errors.Is(reqErr, egress.ErrSSRFBlocked) {
			return wp.RunReceipt{}, wp.NewProviderError(wp.CodeSSRFBlocked, "target n8n endpoint is blocked by SSRF boundary")
		}
		// C-07: Transport/timeout/oversize failure after dispatch -> strictly unknown.
		msg := c.redactText("webhook dispatch outcome unknown after transport or response-bound failure")
		return wp.RunReceipt{
			Status:       wp.StatusUnknown,
			WorkflowRef:  wf.WorkflowRef,
			Version:      wf.Version,
			ErrorCode:    wp.CodeUnavailable,
			ErrorSummary: msg,
			Retryable:    false,
			Investigation: &wp.InvestigationReceipt{
				OperationID:    req.OperationID,
				IdempotencyKey: req.IdempotencyKey,
				HTTPStatus:     status,
				Outcome:        "unknown",
				Summary:        msg,
				CheckedAt:      p.nowUTC().Format(time.RFC3339),
			},
		}, nil
	}

	// C-07: Redirects (3xx), 408, 429, and 5xx are ambiguous after side-effect dispatch -> unknown.
	if status >= 300 && status < 400 {
		msg := fmt.Sprintf("webhook redirect HTTP %d blocked; remote execution outcome unknown", status)
		return wp.RunReceipt{
			Status:       wp.StatusUnknown,
			WorkflowRef:  wf.WorkflowRef,
			Version:      wf.Version,
			ErrorCode:    wp.CodeUnavailable,
			ErrorSummary: msg,
			Retryable:    false,
			Investigation: &wp.InvestigationReceipt{
				OperationID:    req.OperationID,
				IdempotencyKey: req.IdempotencyKey,
				HTTPStatus:     status,
				Outcome:        "redirect_blocked",
				Summary:        msg,
				CheckedAt:      p.nowUTC().Format(time.RFC3339),
			},
		}, nil
	}
	if status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500 {
		code := wp.CodeUnavailable
		if status == http.StatusTooManyRequests {
			code = wp.CodeRateLimited
		}
		msg := c.redactText(fmt.Sprintf("webhook returned ambiguous HTTP %d: %s", status, extractErrorSnippet(raw)))
		return wp.RunReceipt{
			Status:       wp.StatusUnknown,
			WorkflowRef:  wf.WorkflowRef,
			Version:      wf.Version,
			ErrorCode:    code,
			ErrorSummary: msg,
			Retryable:    false,
			Investigation: &wp.InvestigationReceipt{
				OperationID:    req.OperationID,
				IdempotencyKey: req.IdempotencyKey,
				HTTPStatus:     status,
				Outcome:        "unknown",
				Summary:        msg,
				CheckedAt:      p.nowUTC().Format(time.RFC3339),
			},
		}, nil
	}
	if status >= 400 && status < 500 {
		code := wp.CodeInvalidInput
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			code = wp.CodeAuthFailed
		} else if status == http.StatusNotFound {
			code = wp.CodeNotFound
		}
		msg := c.redactText(fmt.Sprintf("webhook rejected request with HTTP %d: %s", status, extractErrorSnippet(raw)))
		return wp.RunReceipt{
			Status:       wp.StatusFailed,
			WorkflowRef:  wf.WorkflowRef,
			Version:      wf.Version,
			ErrorCode:    code,
			ErrorSummary: msg,
			Retryable:    false,
			Investigation: &wp.InvestigationReceipt{
				OperationID:    req.OperationID,
				IdempotencyKey: req.IdempotencyKey,
				HTTPStatus:     status,
				Outcome:        "rejected",
				Summary:        msg,
				CheckedAt:      p.nowUTC().Format(time.RFC3339),
			},
		}, nil
	}
	if status < 200 || status >= 300 {
		msg := fmt.Sprintf("unexpected webhook HTTP status %d", status)
		return wp.RunReceipt{
			Status:       wp.StatusUnknown,
			WorkflowRef:  wf.WorkflowRef,
			Version:      wf.Version,
			ErrorCode:    wp.CodeUnavailable,
			ErrorSummary: msg,
			Retryable:    false,
			Investigation: &wp.InvestigationReceipt{
				OperationID:    req.OperationID,
				IdempotencyKey: req.IdempotencyKey,
				HTTPStatus:     status,
				Outcome:        "unknown",
				Summary:        msg,
				CheckedAt:      p.nowUTC().Format(time.RFC3339),
			},
		}, nil
	}

	contentType := strings.ToLower(strings.TrimSpace(respHeader.Get("Content-Type")))
	trimmedRaw := bytes.TrimSpace(raw)
	var parsedObj map[string]any
	var outputObj map[string]any

	if len(trimmedRaw) == 0 {
		outputObj = map[string]any{}
	} else if err := validateCanonicalJSON(trimmedRaw, maxWebhookResponseBytes); err == nil {
		var anyVal any
		dec := json.NewDecoder(bytes.NewReader(trimmedRaw))
		dec.UseNumber()
		if err := dec.Decode(&anyVal); err != nil {
			msg := "webhook returned undecodable JSON body; execution outcome unknown"
			return c.unknownStartReceipt(wf, req, status, msg, p.nowUTC()), nil
		}
		scrubbed := stripSensitiveWebhookFields(c.egress.ScrubValue(anyVal))
		if objMap, ok := scrubbed.(map[string]any); ok {
			parsedObj = objMap
			outputObj = objMap
		} else {
			outputObj = map[string]any{"value": scrubbed}
		}
	} else {
		if strings.Contains(contentType, "json") || bytes.HasPrefix(trimmedRaw, []byte("{")) || bytes.HasPrefix(trimmedRaw, []byte("[")) {
			msg := "webhook returned malformed or non-canonical JSON body; execution outcome unknown"
			return c.unknownStartReceipt(wf, req, status, msg, p.nowUTC()), nil
		}
		outputObj = map[string]any{"text": c.redactText(string(trimmedRaw))}
	}

	execID := extractExecutionID(parsedObj, respHeader)
	rawOut, _ := json.Marshal(outputObj)
	if len(rawOut) > wp.MaxOutputsBytes {
		rawOut = json.RawMessage(`{"truncated":true}`)
	}

	return wp.RunReceipt{
		Status:        wp.StatusQueued,
		ExternalRunID: execID,
		WorkflowRef:   wf.WorkflowRef,
		Version:       wf.Version,
		StartedAt:     p.nowUTC().Format(time.RFC3339),
		Outputs:       rawOut,
	}, nil
}

func (c *n8nClient) unknownStartReceipt(wf wp.WorkflowDetail, req wp.StartRunRequest, status int, msg string, now time.Time) wp.RunReceipt {
	return wp.RunReceipt{
		Status:       wp.StatusUnknown,
		WorkflowRef:  wf.WorkflowRef,
		Version:      wf.Version,
		ErrorCode:    wp.CodeUnavailable,
		ErrorSummary: msg,
		Retryable:    false,
		Investigation: &wp.InvestigationReceipt{
			OperationID:    req.OperationID,
			IdempotencyKey: req.IdempotencyKey,
			HTTPStatus:     status,
			Outcome:        "unknown",
			Summary:        msg,
			CheckedAt:      now.Format(time.RFC3339),
		},
	}
}

func (p *n8nProvider) GetRun(ctx context.Context, req wp.GetRunRequest) (wp.RunReceipt, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL, false)
	if err != nil {
		return wp.RunReceipt{}, err
	}
	if !validRemoteID(req.ExternalRunID) {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeInvalidInput, "invalid n8n externalRunId")
	}

	status, _, raw, reqErr := c.doRequest(ctx, http.MethodGet, "/api/v1/executions/"+req.ExternalRunID, "includeData=true", nil, true, nil, maxAPIResponseBytes)
	if reqErr != nil {
		if errors.Is(reqErr, egress.ErrSSRFBlocked) {
			return wp.RunReceipt{}, wp.NewProviderError(wp.CodeSSRFBlocked, "target n8n endpoint is blocked by SSRF boundary")
		}
		return p.unknownGetReceipt(req, status, c.redactText("n8n execution query failed")), nil
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeAuthFailed, c.redactText(fmt.Sprintf("n8n rejected authentication (HTTP %d)", status)))
	}
	if status == http.StatusNotFound {
		return wp.RunReceipt{}, wp.NewProviderError(wp.CodeNotFound, "n8n execution not found")
	}
	if status < 200 || status >= 300 {
		msg := c.redactText(fmt.Sprintf("n8n execution API returned HTTP %d: %s", status, extractErrorSnippet(raw)))
		return p.unknownGetReceipt(req, status, msg), nil
	}
	if err := validateCanonicalJSON(raw, maxAPIResponseBytes); err != nil {
		return p.unknownGetReceipt(req, status, "n8n execution API returned invalid or duplicate-key JSON"), nil
	}

	var record struct {
		ID                string `json:"id"`
		WorkflowID        string `json:"workflowId"`
		WorkflowVersionID string `json:"workflowVersionId"`
		Status            string `json:"status"`
		Finished          bool   `json:"finished"`
		StartedAt         string `json:"startedAt"`
		StoppedAt         string `json:"stoppedAt"`
		Data              struct {
			ResultData struct {
				LastNodeExecuted string `json:"lastNodeExecuted"`
				Error            *struct {
					Message string `json:"message"`
					Name    string `json:"name"`
				} `json:"error"`
				RunData map[string][]struct {
					ExecutionStatus string `json:"executionStatus"`
					Error           *struct {
						Message string `json:"message"`
					} `json:"error"`
					Data struct {
						Main [][]struct {
							JSON json.RawMessage `json:"json"`
						} `json:"main"`
					} `json:"data"`
				} `json:"runData"`
			} `json:"resultData"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &record); err != nil || record.ID != req.ExternalRunID {
		return p.unknownGetReceipt(req, status, "n8n execution response ID mismatch"), nil
	}
	if req.WorkflowRef != "" && record.WorkflowID != "" && record.WorkflowID != req.WorkflowRef {
		return p.unknownGetReceipt(req, status, "execution workflowId did not match requested workflowRef"), nil
	}

	canonical := n8nToCanonicalStatus(record.Status)
	startedAt := normalizeRFC3339(record.StartedAt)
	finishedAt := normalizeRFC3339(record.StoppedAt)
	durationMS := computeDurationMS(startedAt, finishedAt)

	// Extract consistent top-level redacted ErrorSummary when execution failed or is unknown.
	var errSummary string
	if record.Data.ResultData.Error != nil && strings.TrimSpace(record.Data.ResultData.Error.Message) != "" {
		msg := record.Data.ResultData.Error.Message
		if record.Data.ResultData.Error.Name != "" {
			msg = record.Data.ResultData.Error.Name + ": " + msg
		}
		errSummary = c.redactText(msg)
	}

	// Build deterministic stepEvents from runData.
	nodeNames := make([]string, 0, len(record.Data.ResultData.RunData))
	for name := range record.Data.ResultData.RunData {
		nodeNames = append(nodeNames, name)
	}
	slices.Sort(nodeNames)

	stepEvents := make([]wp.StepEvent, 0, min(len(nodeNames), wp.MaxStepEvents))
	for _, name := range nodeNames {
		runs := record.Data.ResultData.RunData[name]
		nodeStatus := "completed"
		var nodeErrSummary string
		for _, r := range runs {
			if r.ExecutionStatus != "" {
				nodeStatus = sanitizeSingleLine(r.ExecutionStatus, 64)
			}
			if r.Error != nil && strings.TrimSpace(r.Error.Message) != "" {
				nodeStatus = "error"
				nodeErrSummary = c.redactText(r.Error.Message)
				if errSummary == "" {
					errSummary = c.redactText(name + ": " + r.Error.Message)
				}
			}
		}
		if len(stepEvents) < wp.MaxStepEvents {
			stepEvents = append(stepEvents, wp.StepEvent{
				Event:   "node_executed",
				NodeID:  sanitizeSingleLine(name, 128),
				Title:   sanitizeSingleLine(name, 256),
				Status:  nodeStatus,
				Summary: nodeErrSummary,
			})
		}
	}

	var outputsRaw json.RawMessage
	if canonical == wp.StatusSucceeded {
		outputsRaw = c.extractScrubbedExecutionOutputs(record.Data.ResultData.LastNodeExecuted, nodeNames, record.Data.ResultData.RunData)
	}

	receipt := wp.RunReceipt{
		Status:        canonical,
		ExternalRunID: record.ID,
		WorkflowRef:   sanitizeSingleLine(record.WorkflowID, 128),
		Version:       sanitizeSingleLine(record.WorkflowVersionID, 128),
		StartedAt:     startedAt,
		FinishedAt:    finishedAt,
		Outputs:       outputsRaw,
		StepEvents:    stepEvents,
		Retryable:     false,
	}
	if len(nodeNames) > 0 || durationMS > 0 {
		receipt.Metrics = &wp.RunMetrics{
			TotalSteps: int64(len(nodeNames)),
			DurationMS: durationMS,
		}
	}

	switch canonical {
	case wp.StatusSucceeded, wp.StatusCanceled, wp.StatusQueued, wp.StatusRunning:
		receipt.ErrorSummary = ""
		receipt.ErrorCode = ""
	case wp.StatusWaitingInput:
		receipt.ErrorSummary = ""
		receipt.ErrorCode = ""
		receipt.PendingInput = &wp.PendingInput{
			InterruptID:   record.ID,
			InterruptType: "n8n_wait",
			Title:         "n8n 执行处于等待状态",
			Instructions:  "该执行在 n8n 端处于等待恢复状态，请在 n8n 端完成相应触发或表单后再回查执行状态。",
		}
	case wp.StatusFailed:
		receipt.ErrorCode = wp.CodePluginError
		if errSummary == "" {
			errSummary = "n8n execution failed"
		}
		receipt.ErrorSummary = errSummary
	default:
		receipt.Status = wp.StatusUnknown
		receipt.ErrorCode = wp.CodeUnavailable
		if errSummary == "" {
			errSummary = "unrecognized n8n execution status"
		}
		receipt.ErrorSummary = errSummary
		receipt.Investigation = &wp.InvestigationReceipt{
			OperationID:   req.OperationID,
			ExternalRunID: record.ID,
			HTTPStatus:    status,
			Outcome:       "unknown",
			Summary:       errSummary,
			CheckedAt:     p.nowUTC().Format(time.RFC3339),
		}
	}
	return receipt, nil
}

func (c *n8nClient) extractScrubbedExecutionOutputs(
	lastNode string,
	sortedNodeNames []string,
	runData map[string][]struct {
		ExecutionStatus string `json:"executionStatus"`
		Error           *struct {
			Message string `json:"message"`
		} `json:"error"`
		Data struct {
			Main [][]struct {
				JSON json.RawMessage `json:"json"`
			} `json:"main"`
		} `json:"data"`
	},
) json.RawMessage {
	decodeClean := func(raw json.RawMessage) (any, bool) {
		if len(bytes.TrimSpace(raw)) == 0 {
			return nil, false
		}
		var v any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			return nil, false
		}
		return stripSensitiveWebhookFields(c.egress.ScrubValue(v)), true
	}

	targetNode := strings.TrimSpace(lastNode)
	var outObj map[string]any
	if targetNode != "" {
		if runs, ok := runData[targetNode]; ok && len(runs) > 0 {
			lastRun := runs[len(runs)-1]
			items := make([]any, 0)
			for _, branch := range lastRun.Data.Main {
				for _, item := range branch {
					if cleaned, ok := decodeClean(item.JSON); ok {
						items = append(items, cleaned)
					}
				}
			}
			if len(items) == 1 {
				if m, ok := items[0].(map[string]any); ok {
					outObj = m
				} else {
					outObj = map[string]any{"value": items[0]}
				}
			} else if len(items) > 1 {
				outObj = map[string]any{"items": items}
			}
		}
	}
	if outObj == nil && len(sortedNodeNames) > 0 {
		outObj = make(map[string]any, len(sortedNodeNames))
		for _, name := range sortedNodeNames {
			runs := runData[name]
			if len(runs) == 0 {
				continue
			}
			lastRun := runs[len(runs)-1]
			if len(lastRun.Data.Main) > 0 && len(lastRun.Data.Main[0]) > 0 {
				if cleaned, ok := decodeClean(lastRun.Data.Main[0][0].JSON); ok {
					outObj[name] = cleaned
				}
			}
		}
	}
	if outObj == nil {
		return nil
	}
	encoded, err := json.Marshal(outObj)
	if err != nil || len(encoded) > wp.MaxOutputsBytes {
		return json.RawMessage(`{"truncated":true}`)
	}
	return encoded
}

// stripSensitiveWebhookFields removes residual webhook header maps (such as
// requestHeaders/webhookHeaders/params.headers) so inbound transport secrets
// echoed by n8n Webhook nodes never escape GetRun/StartRun outputs.
func stripSensitiveWebhookFields(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			low := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(k))
			if low == "headers" || low == "rawheaders" || low == "requestheaders" || low == "webhookheaders" {
				continue
			}
			out[k] = stripSensitiveWebhookFields(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = stripSensitiveWebhookFields(elem)
		}
		return out
	default:
		return v
	}
}

func (p *n8nProvider) CancelRun(ctx context.Context, req wp.CancelRunRequest) (wp.CancelResult, error) {
	c, err := p.newClient(req.Config, req.Secrets, req.ProxyURL, false)
	if err != nil {
		return wp.CancelResult{}, err
	}
	if !validRemoteID(req.ExternalRunID) {
		return wp.CancelResult{}, wp.NewProviderError(wp.CodeInvalidInput, "invalid n8n externalRunId")
	}

	status, _, raw, reqErr := c.doRequest(ctx, http.MethodPost, "/api/v1/executions/"+req.ExternalRunID+"/cancel", "", []byte("{}"), true, nil, maxAPIResponseBytes)
	if reqErr != nil {
		if errors.Is(reqErr, egress.ErrSSRFBlocked) {
			return wp.CancelResult{}, wp.NewProviderError(wp.CodeSSRFBlocked, "target n8n endpoint is blocked by SSRF boundary")
		}
		return p.unknownCancelResult(req, status, c.redactText("n8n cancel request outcome unknown after transport failure")), nil
	}
	if status >= 300 && status < 400 {
		return p.unknownCancelResult(req, status, fmt.Sprintf("n8n cancel redirect HTTP %d blocked; outcome unknown", status)), nil
	}
	if status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500 {
		return p.unknownCancelResult(req, status, c.redactText(fmt.Sprintf("n8n cancel returned ambiguous HTTP %d: %s", status, extractErrorSnippet(raw)))), nil
	}
	if status >= 400 && status < 500 {
		code := wp.CodeInvalidInput
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			code = wp.CodeAuthFailed
		} else if status == http.StatusNotFound {
			code = wp.CodeNotFound
		}
		msg := c.redactText(fmt.Sprintf("n8n rejected cancel request (HTTP %d): %s", status, extractErrorSnippet(raw)))
		return wp.CancelResult{
			Status:        wp.StatusFailed,
			Canceled:      false,
			ExternalRunID: req.ExternalRunID,
			ErrorCode:     code,
			ErrorSummary:  msg,
			Retryable:     false,
			Investigation: &wp.InvestigationReceipt{
				OperationID:   req.OperationID,
				ExternalRunID: req.ExternalRunID,
				HTTPStatus:    status,
				Outcome:       "rejected",
				Summary:       msg,
				CheckedAt:     p.nowUTC().Format(time.RFC3339),
			},
		}, nil
	}
	if status < 200 || status >= 300 {
		return p.unknownCancelResult(req, status, fmt.Sprintf("unexpected n8n cancel HTTP status %d", status)), nil
	}

	if err := validateCanonicalJSON(raw, maxAPIResponseBytes); err != nil {
		return p.unknownCancelResult(req, status, "n8n cancel returned malformed or non-canonical JSON"), nil
	}
	var rec struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return p.unknownCancelResult(req, status, "n8n cancel response could not be decoded"), nil
	}
	if rec.ID != "" && rec.ID != req.ExternalRunID {
		return p.unknownCancelResult(req, status, "n8n cancel response execution id conflicted with requested externalRunId"), nil
	}
	canonical := n8nToCanonicalStatus(rec.Status)
	if canonical == wp.StatusCanceled {
		return wp.CancelResult{
			Status:        wp.StatusCanceled,
			Canceled:      true,
			ExternalRunID: req.ExternalRunID,
		}, nil
	}
	if canonical == wp.StatusSucceeded || canonical == wp.StatusFailed {
		msg := fmt.Sprintf("n8n execution had already reached terminal status %s", canonical)
		return wp.CancelResult{
			Status:        canonical,
			Canceled:      false,
			ExternalRunID: req.ExternalRunID,
			ErrorCode:     wp.CodeInvalidInput,
			ErrorSummary:  msg,
			Retryable:     false,
			Investigation: &wp.InvestigationReceipt{
				OperationID:   req.OperationID,
				ExternalRunID: req.ExternalRunID,
				HTTPStatus:    status,
				Outcome:       "already_terminal",
				Summary:       msg,
				CheckedAt:     p.nowUTC().Format(time.RFC3339),
			},
		}, nil
	}
	return p.unknownCancelResult(req, status, "n8n did not confirm execution cancellation"), nil
}

func (p *n8nProvider) unknownGetReceipt(req wp.GetRunRequest, status int, msg string) wp.RunReceipt {
	return wp.RunReceipt{
		Status:        wp.StatusUnknown,
		ExternalRunID: req.ExternalRunID,
		WorkflowRef:   req.WorkflowRef,
		ErrorCode:     wp.CodeUnavailable,
		ErrorSummary:  msg,
		Retryable:     false,
		Investigation: &wp.InvestigationReceipt{
			OperationID:   req.OperationID,
			ExternalRunID: req.ExternalRunID,
			HTTPStatus:    status,
			Outcome:       "unknown",
			Summary:       msg,
			CheckedAt:     p.nowUTC().Format(time.RFC3339),
		},
	}
}

func (p *n8nProvider) unknownCancelResult(req wp.CancelRunRequest, status int, msg string) wp.CancelResult {
	return wp.CancelResult{
		Status:        wp.StatusUnknown,
		Canceled:      false,
		ExternalRunID: req.ExternalRunID,
		ErrorCode:     wp.CodeUnavailable,
		ErrorSummary:  msg,
		Retryable:     false,
		Investigation: &wp.InvestigationReceipt{
			OperationID:   req.OperationID,
			ExternalRunID: req.ExternalRunID,
			HTTPStatus:    status,
			Outcome:       "unknown",
			Summary:       msg,
			CheckedAt:     p.nowUTC().Format(time.RFC3339),
		},
	}
}

func validateWebhookPath(raw string) (string, error) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(raw), "/")
	if trimmed == "" || len(trimmed) > 256 || strings.ContainsAny(trimmed, "\r\n\t ?#\\") || strings.Contains(trimmed, "//") {
		return "", wp.NewProviderError(wp.CodeInvalidInput, "invalid webhook triggerPath")
	}
	segs := strings.Split(trimmed, "/")
	if len(segs) > 8 {
		return "", wp.NewProviderError(wp.CodeInvalidInput, "webhook triggerPath exceeds maximum segment depth")
	}
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || !pathSegmentRe.MatchString(seg) {
			return "", wp.NewProviderError(wp.CodeInvalidInput, "webhook triggerPath contains disallowed segment")
		}
	}
	return trimmed, nil
}

func validateCustomHeaders(headers []wp.HeaderKV) ([]wp.HeaderKV, error) {
	if len(headers) > wp.MaxHeaders {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "headers exceed maximum count of 16")
	}
	seen := make(map[string]bool, len(headers))
	clean := make([]wp.HeaderKV, 0, len(headers))
	for _, h := range headers {
		name := strings.TrimSpace(h.Name)
		if !headerNameRe.MatchString(name) {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "invalid header name")
		}
		lower := strings.ToLower(name)
		if reservedHeaders[lower] || strings.HasPrefix(lower, "x-forwarded-") {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "header name is reserved and cannot be overridden")
		}
		allowed := allowedExactHeaders[lower]
		if !allowed {
			for _, prefix := range allowedHeaderPrefixesLower {
				if strings.HasPrefix(lower, prefix) {
					allowed = true
					break
				}
			}
		}
		if !allowed {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "header name is not in the allowed custom header allowlist")
		}
		if seen[lower] {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "duplicate custom header name")
		}
		seen[lower] = true
		if len(h.Value) > wp.MaxHeaderValueBytes || !utf8.ValidString(h.Value) || strings.ContainsAny(h.Value, "\r\n\x00") {
			return nil, wp.NewProviderError(wp.CodeInvalidInput, "invalid header value")
		}
		clean = append(clean, wp.HeaderKV{Name: name, Value: h.Value})
	}
	return clean, nil
}

func validRemoteID(id string) bool {
	return id != "." && id != ".." && identifierRe.MatchString(id)
}

// extractExecutionID accepts only explicitly labelled, unambiguous execution
// identifiers from headers or response body (ignoring generic business IDs).
func extractExecutionID(obj map[string]any, hdr http.Header) string {
	var id string
	accept := func(v string) bool {
		if !validRemoteID(v) || (id != "" && id != v) {
			return false
		}
		id = v
		return true
	}
	for _, name := range []string{"X-N8N-Execution-Id", "X-Execution-Id"} {
		for _, value := range hdr.Values(name) {
			if !accept(strings.TrimSpace(value)) {
				return ""
			}
		}
	}
	for _, key := range []string{"executionId", "execution_id"} {
		switch v := obj[key].(type) {
		case nil:
		case string:
			if !accept(v) {
				return ""
			}
		case json.Number:
			if !accept(v.String()) {
				return ""
			}
		default:
			return ""
		}
	}
	return id
}

func extractErrorSnippet(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "empty response"
	}
	var obj map[string]any
	if json.Unmarshal(trimmed, &obj) == nil {
		for _, k := range []string{"message", "error", "detail"} {
			if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
	}
	return sanitizeSingleLine(string(trimmed), 256)
}

func validateCanonicalJSON(raw []byte, maxBytes int) error {
	if len(raw) == 0 || len(raw) > maxBytes || bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf}) {
		return errors.New("invalid JSON size or BOM")
	}
	var anyVal any
	return wp.DecodeStrictWithLimit(raw, &anyVal, maxBytes)
}
