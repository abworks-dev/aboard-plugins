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
	safeIDRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	metaKeyRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
)

type sagWikiClient struct {
	egress           *egress.Client
	runtimeToken     string
	defaultDatasetID string
}

type httpOutcome struct {
	httpStatus int
	ambiguous  bool
	rejected   bool
	errCode    string
	summary    string
}

func (p *sagWikiProvider) newClient(rawConfig json.RawMessage, secrets map[string]string, proxyURL string) (*sagWikiClient, error) {
	var cfg sagWikiConfig
	if err := kp.DecodeStrictWithLimit(rawConfig, &cfg, maxFrameBytes); err != nil {
		return nil, kp.NewProviderError(kp.CodeInvalidInput, "invalid SAG Wiki connection config")
	}
	token := secrets["runtimeToken"]
	if !validToken(token) {
		return nil, kp.NewProviderError(kp.CodeInvalidInput, "invalid or missing SAG Wiki runtimeToken")
	}
	endpoint := strings.TrimSpace(cfg.EndpointURL)
	if endpoint == "" {
		return nil, kp.NewProviderError(kp.CodeUnavailable, "managed_local SAG Wiki runtime is not running (missing loopback endpointUrl)")
	}
	if err := validateLoopbackEndpoint(endpoint); err != nil {
		if errors.Is(err, egress.ErrSSRFBlocked) {
			return nil, kp.NewProviderError(kp.CodeSSRFBlocked, "managed_local provider strictly permits loopback (127.0.0.1 / ::1) endpoints only")
		}
		return nil, kp.NewProviderError(kp.CodeInvalidInput, "invalid SAG Wiki loopback endpointUrl")
	}
	client, err := egress.NewClient(egress.Config{
		BaseURL:           endpoint,
		AllowLoopbackHTTP: true,
		ProxyURL:          proxyURL,
		Timeout:           20 * time.Second,
		Secrets:           secrets,
		LookupNetIP:       p.lookupNetIP,
		DialRaw:           p.dialRaw,
	})
	if err != nil {
		if errors.Is(err, egress.ErrSSRFBlocked) {
			return nil, kp.NewProviderError(kp.CodeSSRFBlocked, "target endpoint blocked by SSRF boundary")
		}
		return nil, kp.NewProviderError(kp.CodeInvalidInput, "cannot initialize SAG Wiki loopback client")
	}
	return &sagWikiClient{
		egress:           client,
		runtimeToken:     token,
		defaultDatasetID: strings.TrimSpace(cfg.DefaultDatasetID),
	}, nil
}

func (c *sagWikiClient) doJSON(ctx context.Context, method, route string, query url.Values, payload any) (object, httpOutcome, error) {
	endpoint := c.egress.EndpointURL(route, query)
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, httpOutcome{rejected: true, errCode: kp.CodeInvalidInput, summary: "cannot encode SAG Wiki request"}, nil
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, httpOutcome{rejected: true, errCode: kp.CodeInvalidInput, summary: "invalid SAG Wiki HTTP request"}, nil
	}
	req.Header.Set(runtimeTokenHeader, c.runtimeToken)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil
	}
	res, err := c.egress.Do(req)
	if err != nil {
		if errors.Is(err, egress.ErrSSRFBlocked) {
			return nil, httpOutcome{}, kp.NewProviderError(kp.CodeSSRFBlocked, "target endpoint blocked by SSRF boundary")
		}
		return nil, httpOutcome{ambiguous: true, errCode: kp.CodeUnavailable, summary: "SAG Wiki local runtime unreachable"}, nil
	}
	code := res.StatusCode
	if code < 200 || code >= 300 {
		rawErr, _ := c.egress.ReadBody(res, 16<<10)
		return nil, c.classifyHTTPFailure(code, rawErr), nil
	}
	raw, readErr := c.egress.ReadBody(res, maxBodyBytes)
	if readErr != nil {
		return nil, httpOutcome{httpStatus: code, ambiguous: true, errCode: kp.CodeUnavailable, summary: "oversized or unreadable SAG Wiki response"}, nil
	}
	var doc object
	if kp.DecodeStrictWithLimit(raw, &doc, maxBodyBytes) != nil || doc == nil {
		return nil, httpOutcome{httpStatus: code, ambiguous: true, errCode: kp.CodeUnavailable, summary: "malformed JSON from SAG Wiki local runtime"}, nil
	}
	scrubbed, _ := c.egress.ScrubValue(doc).(object)
	if scrubbed == nil {
		return nil, httpOutcome{httpStatus: code, ambiguous: true, errCode: kp.CodeUnavailable, summary: "empty JSON envelope from SAG Wiki"}, nil
	}
	return scrubbed, httpOutcome{httpStatus: code}, nil
}

func (c *sagWikiClient) classifyHTTPFailure(code int, rawErr []byte) httpOutcome {
	snippet := c.redact(extractErrorMessage(rawErr))
	withSnippet := func(prefix string) string {
		if snippet == "" {
			return prefix
		}
		return c.redact(prefix + ": " + snippet)
	}
	switch {
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return httpOutcome{httpStatus: code, rejected: true, errCode: kp.CodeAuthFailed, summary: withSnippet(fmt.Sprintf("SAG Wiki rejected runtime token (HTTP %d)", code))}
	case code == http.StatusNotFound:
		return httpOutcome{httpStatus: code, rejected: true, errCode: kp.CodeNotFound, summary: withSnippet(fmt.Sprintf("SAG Wiki resource not found (HTTP %d)", code))}
	case code >= 400 && code < 500:
		return httpOutcome{httpStatus: code, rejected: true, errCode: kp.CodeInvalidInput, summary: withSnippet(fmt.Sprintf("SAG Wiki rejected request (HTTP %d)", code))}
	default:
		return httpOutcome{httpStatus: code, ambiguous: true, errCode: kp.CodeUnavailable, summary: withSnippet(fmt.Sprintf("SAG Wiki local runtime error (HTTP %d)", code))}
	}
}

func (c *sagWikiClient) redact(s string) string {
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
		return int(i), err == nil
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
	i, ok := parseOptionalInt(v)
	if !ok || i < 0 {
		return 0
	}
	return int64(i)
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
