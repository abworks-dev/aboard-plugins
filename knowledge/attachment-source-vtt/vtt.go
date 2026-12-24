package attachmentvtt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxInputBytes  = 64 << 20
	maxTextBytes   = 32 << 20
	maxCues        = 20000
	maxCueIDLength = 256
	maxTimestampMS = 1<<53 - 1
	hourMS         = 3600000
)

var (
	ErrInvalidVTT     = errors.New("invalid UTF-8 WebVTT")
	ErrUnsupportedVTT = errors.New("unsupported WebVTT feature")
	ErrInvalidBudget  = errors.New("invalid VTT parse budget")
	ErrBudgetExceeded = errors.New("VTT parse budget exceeded")
)

// Budget bounds the input bytes and cue count within the Knowledge ceilings.
type Budget struct {
	MaxBytes int
	MaxCues  int
}

// Document binds the parsed cues to the exact input bytes.
type Document struct {
	InputSHA256 string
	InputBytes  int
	Units       []Unit
}

type Unit struct {
	ID       string
	Text     string
	Location CueLocation
}

// CueLocation uses one-based file order independently of the optional cue ID.
type CueLocation struct {
	CueOccurrence int
	CueID         string
	StartMS       int64
	EndMS         int64
}

type lines struct {
	remaining string
}

func (l *lines) next() string {
	line := l.remaining
	end := strings.IndexAny(line, "\r\n")
	if end < 0 {
		l.remaining = ""
		return line
	}
	l.remaining = line[end+1:]
	if line[end] == '\r' {
		l.remaining = strings.TrimPrefix(l.remaining, "\n")
	}
	return line[:end]
}

// ParseVTT reads UTF-8 plain-text WebVTT cues and their timed locations. It
// skips NOTE comments and rejects features with unsupported display or timing
// semantics, including cue settings, cue markup and STYLE or REGION blocks.
func ParseVTT(ctx context.Context, raw []byte, budget Budget) (Document, error) {
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	if budget.MaxBytes < 1 || budget.MaxCues < 1 {
		return Document{}, ErrInvalidBudget
	}
	if len(raw) > min(budget.MaxBytes, maxInputBytes) {
		return Document{}, ErrBudgetExceeded
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return Document{}, ErrInvalidVTT
	}

	input := lines{remaining: strings.TrimPrefix(string(raw), "\ufeff")}
	header := input.next()
	if !startsBlock(header, "WEBVTT") || strings.Contains(header, "-->") {
		return Document{}, ErrInvalidVTT
	}
	if input.next() != "" {
		return Document{}, fmt.Errorf("%w: header metadata", ErrUnsupportedVTT)
	}

	var units []Unit
	var previousStart int64
	var textBytes int
	for input.remaining != "" {
		if err := ctx.Err(); err != nil {
			return Document{}, err
		}
		first := input.next()
		switch {
		case first == "":
			continue
		case startsBlock(first, "NOTE"):
			if err := skipNote(ctx, &input, first); err != nil {
				return Document{}, err
			}
			continue
		case strings.TrimRight(first, " \t") == "STYLE" || strings.TrimRight(first, " \t") == "REGION":
			return Document{}, fmt.Errorf("%w: STYLE or REGION block", ErrUnsupportedVTT)
		}

		occurrence := len(units) + 1
		if occurrence > min(budget.MaxCues, maxCues) {
			return Document{}, ErrBudgetExceeded
		}
		var id string
		timing := first
		if !strings.Contains(first, "-->") {
			id = first
			if utf8.RuneCountInString(id) > maxCueIDLength {
				return Document{}, fmt.Errorf("%w: cue %d has an invalid identifier", ErrInvalidVTT, occurrence)
			}
			timing = input.next()
		}
		start, end, err := parseTiming(timing)
		if err != nil {
			return Document{}, fmt.Errorf("cue %d: %w", occurrence, err)
		}
		if start < previousStart {
			return Document{}, fmt.Errorf("%w: cue %d starts before the previous cue", ErrInvalidVTT, occurrence)
		}
		text, err := readCueText(ctx, &input, maxTextBytes-textBytes)
		if err != nil {
			return Document{}, fmt.Errorf("cue %d: %w", occurrence, err)
		}
		textBytes += len(text)
		previousStart = start
		units = append(units, Unit{
			ID:   fmt.Sprintf("cue-%06d", occurrence),
			Text: text,
			Location: CueLocation{
				CueOccurrence: occurrence,
				CueID:         strings.Clone(id),
				StartMS:       start,
				EndMS:         end,
			},
		})
	}
	if len(units) == 0 {
		return Document{}, fmt.Errorf("%w: no indexable cues", ErrInvalidVTT)
	}
	digest := sha256.Sum256(raw)
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	return Document{InputSHA256: hex.EncodeToString(digest[:]), InputBytes: len(raw), Units: units}, nil
}

func startsBlock(line, prefix string) bool {
	suffix, found := strings.CutPrefix(line, prefix)
	return found && (suffix == "" || suffix[0] == ' ' || suffix[0] == '\t')
}

func skipNote(ctx context.Context, input *lines, line string) error {
	for line != "" {
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.Contains(line, "-->") {
			return fmt.Errorf("%w: NOTE contains a timing separator", ErrInvalidVTT)
		}
		line = input.next()
	}
	return nil
}

func parseTiming(line string) (int64, int64, error) {
	start, end, found := strings.Cut(line, "-->")
	if !found || start == "" || end == "" || !strings.ContainsRune(" \t", rune(start[len(start)-1])) ||
		!strings.ContainsRune(" \t", rune(end[0])) {
		return 0, 0, fmt.Errorf("%w: expected a timing line", ErrInvalidVTT)
	}
	start = strings.TrimRight(start, " \t")
	end = strings.Trim(end, " \t")
	if setting := strings.IndexAny(end, " \t"); setting >= 0 {
		return 0, 0, fmt.Errorf("%w: cue settings", ErrUnsupportedVTT)
	}
	startMS, okStart := parseTimestamp(start)
	endMS, okEnd := parseTimestamp(end)
	if !okStart || !okEnd || endMS <= startMS {
		return 0, 0, fmt.Errorf("%w: invalid cue time range", ErrInvalidVTT)
	}
	return startMS, endMS, nil
}

func parseTimestamp(timestamp string) (int64, bool) {
	first, rest, _ := strings.Cut(timestamp, ":")
	minute := first
	var hours uint64
	if middle, seconds, hasHours := strings.Cut(rest, ":"); hasHours {
		var err error
		hours, err = strconv.ParseUint(first, 10, 64)
		if len(first) < 2 || err != nil {
			return 0, false
		}
		minute, rest = middle, seconds
	}
	second, millis, _ := strings.Cut(rest, ".")
	if len(minute) != 2 || len(second) != 2 || len(millis) != 3 {
		return 0, false
	}
	m, minuteErr := strconv.ParseUint(minute, 10, 64)
	s, secondErr := strconv.ParseUint(second, 10, 64)
	ms, millisErr := strconv.ParseUint(millis, 10, 64)
	if minuteErr != nil || secondErr != nil || millisErr != nil || m > 59 || s > 59 {
		return 0, false
	}
	remainder := (m*60+s)*1000 + ms
	if hours > (maxTimestampMS-remainder)/hourMS {
		return 0, false
	}
	return int64(hours*hourMS + remainder), true
}

func readCueText(ctx context.Context, input *lines, remainingBudget int) (string, error) {
	var text strings.Builder
	separator := ""
	for input.remaining != "" {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		line := input.next()
		if line == "" {
			break
		}
		if strings.Contains(line, "-->") {
			return "", fmt.Errorf("%w: cue text contains a timing separator", ErrInvalidVTT)
		}
		decoded, err := decodeCueLine(ctx, line)
		if err != nil {
			return "", err
		}
		if text.Len()+len(separator)+len(decoded) > remainingBudget {
			return "", ErrBudgetExceeded
		}
		text.WriteString(separator)
		text.WriteString(decoded)
		separator = "\n"
	}
	if strings.TrimSpace(text.String()) == "" {
		return "", fmt.Errorf("%w: empty cue text", ErrInvalidVTT)
	}
	return text.String(), nil
}

var textEscapes = map[string]string{
	"amp": "&", "lt": "<", "gt": ">", "nbsp": "\u00a0", "lrm": "\u200e", "rlm": "\u200f",
}

func decodeCueLine(ctx context.Context, line string) (string, error) {
	if strings.ContainsRune(line, '<') {
		return "", fmt.Errorf("%w: cue markup or inline timestamps", ErrUnsupportedVTT)
	}
	if !strings.ContainsRune(line, '&') {
		return line, nil
	}
	var text strings.Builder
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		prefix, escape, found := strings.Cut(line, "&")
		text.WriteString(prefix)
		if !found {
			return text.String(), nil
		}
		name, tail, ended := strings.Cut(escape, ";")
		value, supported := textEscapes[name]
		if !ended || !supported {
			return "", fmt.Errorf("%w: cue text escape", ErrUnsupportedVTT)
		}
		text.WriteString(value)
		line = tail
	}
}
