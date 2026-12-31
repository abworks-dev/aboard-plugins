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
	"strings"
	"time"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/egress"
)

type jsonNumber = json.Number

var safeID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}$`)

type difyClient struct {
	egress  *egress.Client
	apiKey  string
	secrets map[string]string
}

type httpOutcome struct {
	httpStatus int
	ambiguous  bool
	rejected   bool
	authFailed bool
	notFound   bool
	errCode    string
	summary    string
}

func (p *difyProvider) newClient(rawConfig json.RawMessage, secrets map[string]string, proxyURL string) (*difyClient, error) {
	var cfg difyConfig
	if err := wp.DecodeStrictWithLimit(rawConfig, &cfg, maxFrameBytes); err != nil {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "invalid Dify connection config")
	}
	apiKey := secrets["apiKey"]
	if !validAPIKey(apiKey) {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "invalid or missing Dify apiKey")
	}
	baseURL := strings.TrimSpace(cfg.BaseURL)
	parsed, _, err := egress.ParseEndpointURL(baseURL, cfg.AllowLoopbackHTTP)
	if err != nil {
		if errors.Is(err, egress.ErrSSRFBlocked) {
			return nil, wp.NewProviderError(wp.CodeSSRFBlocked, "target Dify endpoint is blocked by SSRF boundary")
		}
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "invalid Dify baseUrl")
	}
	if !strings.HasSuffix(parsed.Path, "/v1") {
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "Dify baseUrl must end in /v1")
	}

	client, err := egress.NewClient(egress.Config{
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
			return nil, wp.NewProviderError(wp.CodeSSRFBlocked, "target Dify endpoint is blocked by SSRF boundary")
		}
		return nil, wp.NewProviderError(wp.CodeInvalidInput, "cannot initialize Dify egress client")
	}
	return &difyClient{
		egress:  client,
		apiKey:  apiKey,
		secrets: secrets,
	}, nil
}

func (c *difyClient) send(ctx context.Context, route string, query url.Values, payload object, stream bool) (*http.Response, httpOutcome, error) {
	endpoint := c.egress.EndpointURL(route, query)
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, httpOutcome{rejected: true, errCode: wp.CodeInvalidInput, summary: "cannot encode Dify request payload"}, nil
		}
		body = bytes.NewReader(raw)
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, httpOutcome{rejected: true, errCode: wp.CodeInvalidInput, summary: "invalid Dify HTTP request"}, nil
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil // Never allow automatic replay of mutating POST requests.
	}

	var res *http.Response
	if stream {
		res, err = c.egress.DoStream(req)
	} else {
		res, err = c.egress.Do(req)
	}
	if err != nil {
		if errors.Is(err, egress.ErrSSRFBlocked) {
			return nil, httpOutcome{}, wp.NewProviderError(wp.CodeSSRFBlocked, "target Dify endpoint is blocked by SSRF boundary")
		}
		return nil, httpOutcome{
			ambiguous: true,
			errCode:   wp.CodeUnavailable,
			summary:   "Dify request could not be confirmed; do not resend automatically",
		}, nil
	}

	code := res.StatusCode
	if code >= 200 && code < 300 {
		return res, httpOutcome{httpStatus: code}, nil
	}
	rawErr, _ := c.egress.ReadBody(res, 16<<10)
	snippet := c.redact(extractErrorMessage(rawErr))

	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		msg := fmt.Sprintf("Dify rejected authentication (HTTP %d)", code)
		if snippet != "" {
			msg = c.redact(msg + ": " + snippet)
		}
		return nil, httpOutcome{httpStatus: code, rejected: true, authFailed: true, errCode: wp.CodeAuthFailed, summary: msg}, nil
	}
	if code == http.StatusNotFound {
		msg := fmt.Sprintf("Dify resource not found (HTTP %d)", code)
		if snippet != "" {
			msg = c.redact(msg + ": " + snippet)
		}
		return nil, httpOutcome{httpStatus: code, rejected: true, notFound: true, errCode: wp.CodeNotFound, summary: msg}, nil
	}
	if code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests {
		msg := fmt.Sprintf("Dify rejected request (HTTP %d)", code)
		if snippet != "" {
			msg = c.redact(msg + ": " + snippet)
		}
		return nil, httpOutcome{httpStatus: code, rejected: true, errCode: wp.CodeInvalidInput, summary: msg}, nil
	}
	if code == http.StatusTooManyRequests {
		return nil, httpOutcome{
			httpStatus: code,
			ambiguous:  true,
			errCode:    wp.CodeRateLimited,
			summary:    fmt.Sprintf("Dify rate-limited request (HTTP %d); remote outcome unknown", code),
		}, nil
	}
	if code >= 300 && code < 400 {
		return nil, httpOutcome{
			httpStatus: code,
			ambiguous:  true,
			errCode:    wp.CodeUnavailable,
			summary:    fmt.Sprintf("Dify redirect (HTTP %d) blocked; remote outcome unknown", code),
		}, nil
	}
	msg := fmt.Sprintf("Dify returned ambiguous HTTP %d", code)
	if snippet != "" {
		msg = c.redact(msg + ": " + snippet)
	}
	return nil, httpOutcome{
		httpStatus: code,
		ambiguous:  true,
		errCode:    wp.CodeUnavailable,
		summary:    msg,
	}, nil
}

func (c *difyClient) decodeObject(raw []byte) object {
	var doc object
	if wp.DecodeStrictWithLimit(raw, &doc, maxBodyBytes) != nil || doc == nil {
		return nil
	}
	scrubbed, _ := c.egress.ScrubValue(doc).(object)
	return scrubbed
}

func (c *difyClient) fetch(ctx context.Context, route string, query url.Values, payload object) (object, httpOutcome, error) {
	res, outcome, err := c.send(ctx, route, query, payload, false)
	if err != nil || res == nil {
		return nil, outcome, err
	}
	raw, readErr := c.egress.ReadBody(res, maxBodyBytes)
	if readErr != nil {
		return nil, httpOutcome{
			httpStatus: outcome.httpStatus,
			ambiguous:  true,
			errCode:    wp.CodeUnavailable,
			summary:    "Malformed or oversized Dify response",
		}, nil
	}
	doc := c.decodeObject(raw)
	if doc == nil {
		return nil, httpOutcome{
			httpStatus: outcome.httpStatus,
			ambiguous:  true,
			errCode:    wp.CodeUnavailable,
			summary:    "Malformed or non-canonical JSON returned by Dify",
		}, nil
	}
	return doc, outcome, nil
}

func (c *difyClient) redact(s string) string {
	return c.egress.RedactText(s, wp.MaxErrorMsgBytes)
}

func extractErrorMessage(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var doc map[string]any
	if json.Unmarshal(trimmed, &doc) == nil {
		for _, k := range []string{"message", "error", "detail"} {
			if v, ok := doc[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
	}
	return sanitizeSingleLine(string(trimmed), 256)
}
