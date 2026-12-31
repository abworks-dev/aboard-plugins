package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider/egress"
)

type jsonNumber = json.Number

var (
	safeIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	metaKeyRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
)

type ragflowClient struct {
	egress           *egress.Client
	apiKey           string
	defaultDatasetID string
	hasAPIPrefix     bool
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

func (p *ragflowProvider) newClient(rawConfig json.RawMessage, secrets map[string]string, proxyURL string) (*ragflowClient, error) {
	var cfg ragflowConfig
	if err := kp.DecodeStrictWithLimit(rawConfig, &cfg, maxFrameBytes); err != nil {
		return nil, kp.NewProviderError(kp.CodeInvalidInput, "invalid RAGFlow connection config")
	}
	apiKey := secrets["apiKey"]
	if !validAPIKey(apiKey) {
		return nil, kp.NewProviderError(kp.CodeInvalidInput, "invalid or missing RAGFlow apiKey")
	}
	baseURL := strings.TrimSpace(cfg.BaseURL)
	parsed, _, err := egress.ParseEndpointURL(baseURL, cfg.AllowLoopbackHTTP)
	if err != nil {
		if errors.Is(err, egress.ErrSSRFBlocked) {
			return nil, kp.NewProviderError(kp.CodeSSRFBlocked, "target RAGFlow endpoint is blocked by SSRF boundary")
		}
		return nil, kp.NewProviderError(kp.CodeInvalidInput, "invalid RAGFlow baseUrl")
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
			return nil, kp.NewProviderError(kp.CodeSSRFBlocked, "target RAGFlow endpoint is blocked by SSRF boundary")
		}
		return nil, kp.NewProviderError(kp.CodeInvalidInput, "cannot initialize RAGFlow egress client")
	}
	return &ragflowClient{
		egress:           client,
		apiKey:           apiKey,
		defaultDatasetID: strings.TrimSpace(cfg.DefaultDatasetID),
		hasAPIPrefix:     strings.HasSuffix(parsed.Path, "/api/v1"),
	}, nil
}

func (c *ragflowClient) apiRoute(subpath string) string {
	if !strings.HasPrefix(subpath, "/") {
		subpath = "/" + subpath
	}
	if c.hasAPIPrefix {
		return subpath
	}
	return "/api/v1" + subpath
}

func (c *ragflowClient) doJSON(ctx context.Context, method, subpath string, query url.Values, payload any) (object, httpOutcome, error) {
	endpoint := c.egress.EndpointURL(c.apiRoute(subpath), query)
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, httpOutcome{rejected: true, errCode: kp.CodeInvalidInput, summary: "cannot encode RAGFlow request payload"}, nil
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, httpOutcome{rejected: true, errCode: kp.CodeInvalidInput, summary: "invalid RAGFlow HTTP request"}, nil
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil
	}
	return c.executeAndDecode(req)
}

func (c *ragflowClient) doMultipartFile(ctx context.Context, subpath, filename, content string) (object, httpOutcome, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return nil, httpOutcome{rejected: true, errCode: kp.CodeInvalidInput, summary: "cannot prepare RAGFlow upload payload"}, nil
	}
	if _, err := io.WriteString(part, content); err != nil {
		return nil, httpOutcome{rejected: true, errCode: kp.CodeInvalidInput, summary: "cannot write RAGFlow upload payload"}, nil
	}
	if err := mw.Close(); err != nil {
		return nil, httpOutcome{rejected: true, errCode: kp.CodeInvalidInput, summary: "cannot finalize RAGFlow upload payload"}, nil
	}
	endpoint := c.egress.EndpointURL(c.apiRoute(subpath), nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(buf.Bytes()))
	if err != nil {
		return nil, httpOutcome{rejected: true, errCode: kp.CodeInvalidInput, summary: "invalid RAGFlow upload request"}, nil
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.GetBody = nil
	return c.executeAndDecode(req)
}

func (c *ragflowClient) executeAndDecode(req *http.Request) (object, httpOutcome, error) {
	res, err := c.egress.Do(req)
	if err != nil {
		if errors.Is(err, egress.ErrSSRFBlocked) {
			return nil, httpOutcome{}, kp.NewProviderError(kp.CodeSSRFBlocked, "target RAGFlow endpoint is blocked by SSRF boundary")
		}
		return nil, httpOutcome{
			ambiguous: true,
			errCode:   kp.CodeUnavailable,
			summary:   "RAGFlow request could not be confirmed; do not resend automatically",
		}, nil
	}
	code := res.StatusCode
	if code < 200 || code >= 300 {
		rawErr, _ := c.egress.ReadBody(res, 16<<10)
		return nil, c.classifyHTTPFailure(code, rawErr), nil
	}
	raw, readErr := c.egress.ReadBody(res, maxBodyBytes)
	if readErr != nil {
		return nil, httpOutcome{
			httpStatus: code,
			ambiguous:  true,
			errCode:    kp.CodeUnavailable,
			summary:    "Malformed or oversized RAGFlow response",
		}, nil
	}
	var doc object
	if kp.DecodeStrictWithLimit(raw, &doc, maxBodyBytes) != nil || doc == nil {
		return nil, httpOutcome{
			httpStatus: code,
			ambiguous:  true,
			errCode:    kp.CodeUnavailable,
			summary:    "Malformed or non-canonical JSON returned by RAGFlow",
		}, nil
	}
	scrubbed, _ := c.egress.ScrubValue(doc).(object)
	if scrubbed == nil {
		return nil, httpOutcome{
			httpStatus: code,
			ambiguous:  true,
			errCode:    kp.CodeUnavailable,
			summary:    "Empty JSON envelope returned by RAGFlow",
		}, nil
	}
	if apiCode, hasCode := parseOptionalInt(scrubbed["code"]); hasCode && apiCode != 0 {
		msg := c.redact(str(scrubbed["message"]))
		if msg == "" {
			msg = fmt.Sprintf("RAGFlow API error code %d", apiCode)
		}
		if apiCode == 109 || apiCode == 401 || apiCode == 403 {
			return nil, httpOutcome{httpStatus: code, rejected: true, authFailed: true, errCode: kp.CodeAuthFailed, summary: msg}, nil
		}
		if apiCode == 102 || apiCode == 404 {
			return nil, httpOutcome{httpStatus: code, rejected: true, notFound: true, errCode: kp.CodeNotFound, summary: msg}, nil
		}
		if apiCode >= 500 {
			return nil, httpOutcome{httpStatus: code, ambiguous: true, errCode: kp.CodeUnavailable, summary: msg}, nil
		}
		return nil, httpOutcome{httpStatus: code, rejected: true, errCode: kp.CodeInvalidInput, summary: msg}, nil
	}
	return scrubbed, httpOutcome{httpStatus: code}, nil
}

func (c *ragflowClient) classifyHTTPFailure(code int, rawErr []byte) httpOutcome {
	snippet := c.redact(extractErrorMessage(rawErr))
	withSnippet := func(prefix string) string {
		if snippet == "" {
			return prefix
		}
		return c.redact(prefix + ": " + snippet)
	}
	switch {
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return httpOutcome{httpStatus: code, rejected: true, authFailed: true, errCode: kp.CodeAuthFailed, summary: withSnippet(fmt.Sprintf("RAGFlow rejected authentication (HTTP %d)", code))}
	case code == http.StatusNotFound:
		return httpOutcome{httpStatus: code, rejected: true, notFound: true, errCode: kp.CodeNotFound, summary: withSnippet(fmt.Sprintf("RAGFlow resource not found (HTTP %d)", code))}
	case code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests:
		return httpOutcome{httpStatus: code, rejected: true, errCode: kp.CodeInvalidInput, summary: withSnippet(fmt.Sprintf("RAGFlow rejected request (HTTP %d)", code))}
	case code == http.StatusTooManyRequests:
		return httpOutcome{httpStatus: code, ambiguous: true, errCode: kp.CodeRateLimited, summary: fmt.Sprintf("RAGFlow rate-limited request (HTTP %d); remote outcome unknown", code)}
	case code >= 300 && code < 400:
		return httpOutcome{httpStatus: code, ambiguous: true, errCode: kp.CodeUnavailable, summary: fmt.Sprintf("RAGFlow redirect (HTTP %d) blocked; remote outcome unknown", code)}
	default:
		return httpOutcome{httpStatus: code, ambiguous: true, errCode: kp.CodeUnavailable, summary: withSnippet(fmt.Sprintf("RAGFlow returned ambiguous HTTP %d", code))}
	}
}

func (c *ragflowClient) redact(s string) string {
	return c.egress.RedactText(s, kp.MaxErrorMsgBytes)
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

type pageCursor struct {
	Page int `json:"page"`
}

func encodePageCursor(page int) string {
	raw, _ := json.Marshal(pageCursor{Page: page})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodePageCursor(raw string) (int, error) {
	if raw == "" {
		return 1, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, kp.NewProviderError(kp.CodeInvalidInput, "invalid pagination cursor")
	}
	var c pageCursor
	if kp.DecodeStrictWithLimit(decoded, &c, 256) != nil || c.Page < 1 || c.Page > 99999 {
		return 0, kp.NewProviderError(kp.CodeInvalidInput, "invalid pagination cursor page")
	}
	return c.Page, nil
}

func sanitizeSingleLine(s string, maxBytes int) string {
	if maxBytes <= 0 || s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	b.Grow(min(len(s), maxBytes))
	lastSpace := false
	for _, r := range s {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			if r == '\n' || r == '\r' || r == '\t' {
				r = ' '
			} else {
				continue
			}
		}
		if unicode.IsSpace(r) {
			if b.Len() == 0 || lastSpace {
				continue
			}
			lastSpace = true
			r = ' '
		} else {
			lastSpace = false
		}
		if b.Len()+utf8.RuneLen(r) > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func sanitizeMultiline(s string, maxBytes int) string {
	if maxBytes <= 0 || s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	b.Grow(min(len(s), maxBytes))
	for _, r := range s {
		if r == utf8.RuneError || (r != '\n' && r != '\r' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r))) {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func str(v any) string { s, _ := v.(string); return s }
func obj(v any) object { m, _ := v.(object); return m }

func parseOptionalInt(v any) (int, bool) {
	switch x := v.(type) {
	case jsonNumber:
		i, err := x.Int64()
		if err != nil {
			return 0, false
		}
		return int(i), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || math.Trunc(x) != x {
			return 0, false
		}
		return int(x), true
	case int:
		return x, true
	case int64:
		return int(x), true
	case string:
		i, err := strconv.Atoi(strings.TrimSpace(x))
		return i, err == nil
	default:
		return 0, false
	}
}

func nonNegInt(v any) int {
	i, ok := parseOptionalInt(v)
	if !ok || i < 0 {
		return 0
	}
	return i
}

func nonNegInt64(v any) int64 {
	switch x := v.(type) {
	case jsonNumber:
		i, err := x.Int64()
		if err != nil || i < 0 {
			return 0
		}
		return i
	case int64:
		if x < 0 {
			return 0
		}
		return x
	case int:
		if x < 0 {
			return 0
		}
		return int64(x)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || x < 0 {
			return 0
		}
		return int64(x)
	default:
		return 0
	}
}

func parseFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case jsonNumber:
		f, err := x.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case int:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func clampScore(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return math.Round(v*10000) / 10000
}

func parseTimestampRFC3339(v any) string {
	switch x := v.(type) {
	case jsonNumber:
		if n, err := x.Int64(); err == nil && n > 0 {
			if n > 1e12 {
				return time.UnixMilli(n).UTC().Format(time.RFC3339)
			}
			return time.Unix(n, 0).UTC().Format(time.RFC3339)
		}
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return ""
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, time.RFC1123, "2006-01-02 15:04:05"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC().Format(time.RFC3339)
			}
		}
	}
	return ""
}
