package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
)

const (
	maxFrameBytes    = 4 << 20
	maxBodyBytes     = 2 << 20
	maxStreamBytes   = 4 << 20
	maxStepEventsCap = 128
	maxProgressEmits = 200
	defaultPageLimit = 20
	maxPageLimit     = 100
)

type object = map[string]any
type jsonNumber = json.Number

var (
	safeIDRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	metaKeyRe   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
	schemaKeyRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
	eventCodeRe = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)
)

// serveDualDomain peeks the first 4-byte length-prefixed hello frame to route
// the invocation to either aboard.knowledge-provider/1 or aboard.workflow-provider/1
// while replaying the untouched hello bytes into the target SDK's strict wire loop.
func serveDualDomain(
	ctx context.Context,
	r io.Reader,
	w io.Writer,
	kb kp.Provider,
	wf wp.Provider,
	frameLimit uint32,
) error {
	if ctx == nil || r == nil || w == nil || kb == nil || wf == nil {
		return kp.ErrProtocol
	}
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return kp.ErrProtocol
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || n > kp.MaxHandshakeBytes {
		return kp.ErrProtocol
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return kp.ErrProtocol
	}
	var peek struct {
		Protocol string `json:"protocol"`
	}
	if err := json.Unmarshal(body, &peek); err != nil {
		return kp.ErrProtocol
	}
	replayed := io.MultiReader(bytes.NewReader(hdr[:]), bytes.NewReader(body), r)
	switch peek.Protocol {
	case kp.Protocol:
		return kp.ServeWithOptions(ctx, replayed, w, kb, kp.ServeOptions{MaxFrameBytes: frameLimit})
	case wp.Protocol:
		return wp.ServeWithOptions(ctx, replayed, w, wf, wp.ServeOptions{MaxFrameBytes: frameLimit})
	default:
		return kp.ErrProtocol
	}
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	if err := serveDualDomain(
		context.Background(),
		os.Stdin,
		os.Stdout,
		newDifyKnowledgeProvider(),
		newDifyWorkflowProvider(),
		maxFrameBytes,
	); err != nil {
		fmt.Fprintln(os.Stderr, "Dify dual-domain provider worker failed")
		os.Exit(1)
	}
}

func validAPIKey(key string) bool {
	return key != "" && len(key) <= 4096 && utf8.ValidString(key) &&
		strings.TrimSpace(key) == key && !strings.ContainsAny(key, " \t\r\n") &&
		strings.IndexFunc(key, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
		}) < 0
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
	switch x := v.(type) {
	case jsonNumber:
		i, err := x.Int64()
		if err != nil || i < 0 || i > 1<<53-1 {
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
	default:
		return 0
	}
}

func parseOptionalFloat(v any) (float64, bool) {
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

func unixSecondsToRFC3339(ts int64) string {
	if ts <= 0 {
		return ""
	}
	return time.Unix(ts, 0).UTC().Format(time.RFC3339)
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
