package attachmentsource

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxInputBytes  = 64 << 20
	maxTextBytes   = 32 << 20
	maxCues        = 50000
	maxCueIDLength = 256
	maxTimestampMS = 1<<53 - 1
	hourMS         = 3600000
)

var (
	ErrInvalidSRT     = errors.New("invalid UTF-8 SRT")
	ErrInvalidBudget  = errors.New("invalid SRT parse budget")
	ErrBudgetExceeded = errors.New("SRT parse budget exceeded")

	cueTimingPrefix = regexp.MustCompile(`^[\t ]*[0-9]{2,}:[0-9]{2}(?::[0-9]{2})?[,.][0-9]{3}[\t ]*-->`)
)

// Budget bounds the input bytes and number of cues. The parser also enforces
// the Knowledge document ceilings for bytes, text and cue count.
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

// CueLocation uses one-based file order independently of the original ID.
type CueLocation struct {
	CueOccurrence int
	CueID         string
	StartMS       int64
	EndMS         int64
}

// ParseSRT parses complete UTF-8 SubRip cues with numeric identifiers and
// comma-separated milliseconds. It accepts LF and CRLF and an initial UTF-8
// BOM. Line breaks in cue text are represented as LF.
func ParseSRT(ctx context.Context, raw []byte, budget Budget) (Document, error) {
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
		return Document{}, ErrInvalidSRT
	}

	remaining := strings.TrimPrefix(string(raw), "\ufeff")
	nextLine := func() string {
		line, rest, newline := strings.Cut(remaining, "\n")
		remaining = rest
		if newline {
			line = strings.TrimSuffix(line, "\r")
		}
		return line
	}
	var units []Unit
	var totalTextBytes int
	for remaining != "" {
		if err := ctx.Err(); err != nil {
			return Document{}, err
		}
		id := strings.Trim(nextLine(), " \t")
		if id == "" {
			continue
		}
		occurrence := len(units) + 1
		if occurrence > min(budget.MaxCues, maxCues) {
			return Document{}, ErrBudgetExceeded
		}
		if !validCueID(id) {
			return Document{}, fmt.Errorf("%w: cue %d has an invalid identifier", ErrInvalidSRT, occurrence)
		}
		start, end, found := strings.Cut(nextLine(), "-->")
		startMS, validStart := parseSRTTime(strings.Trim(start, " \t"))
		endMS, validEnd := parseSRTTime(strings.Trim(end, " \t"))
		if !found || !validStart || !validEnd || endMS <= startMS {
			return Document{}, fmt.Errorf("%w: cue %d has an invalid time range", ErrInvalidSRT, occurrence)
		}

		var text strings.Builder
		separator := ""
		for remaining != "" {
			if err := ctx.Err(); err != nil {
				return Document{}, err
			}
			line := nextLine()
			if strings.Trim(line, " \t") == "" {
				break
			}
			if strings.ContainsRune(line, '\r') || cueTimingPrefix.MatchString(line) {
				return Document{}, fmt.Errorf("%w: cue %d has an invalid text line", ErrInvalidSRT, occurrence)
			}
			lineBytes := len(separator) + len(line)
			if totalTextBytes+lineBytes > maxTextBytes {
				return Document{}, ErrBudgetExceeded
			}
			totalTextBytes += lineBytes
			text.WriteString(separator)
			text.WriteString(line)
			separator = "\n"
		}
		if strings.TrimSpace(text.String()) == "" {
			return Document{}, fmt.Errorf("%w: cue %d has no text", ErrInvalidSRT, occurrence)
		}
		units = append(units, Unit{
			ID:   fmt.Sprintf("cue-%06d", occurrence),
			Text: text.String(),
			Location: CueLocation{
				CueOccurrence: occurrence,
				CueID:         strings.Clone(id),
				StartMS:       startMS,
				EndMS:         endMS,
			},
		})
	}
	if len(units) == 0 {
		return Document{}, ErrInvalidSRT
	}

	digest := sha256.Sum256(raw)
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	return Document{InputSHA256: hex.EncodeToString(digest[:]), InputBytes: len(raw), Units: units}, nil
}

func validCueID(id string) bool {
	if id == "" || len(id) > maxCueIDLength {
		return false
	}
	for _, digit := range id {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

func parseSRTTime(timestamp string) (int64, bool) {
	hour, rest, _ := strings.Cut(timestamp, ":")
	minute, rest, _ := strings.Cut(rest, ":")
	second, millis, _ := strings.Cut(rest, ",")
	if len(hour) < 2 || len(minute) != 2 || len(second) != 2 || len(millis) != 3 {
		return 0, false
	}
	h, hourErr := strconv.ParseUint(hour, 10, 64)
	m, minuteErr := strconv.ParseUint(minute, 10, 64)
	s, secondErr := strconv.ParseUint(second, 10, 64)
	ms, millisErr := strconv.ParseUint(millis, 10, 64)
	if hourErr != nil || minuteErr != nil || secondErr != nil || millisErr != nil || m > 59 || s > 59 {
		return 0, false
	}
	remainder := (m*60+s)*1000 + ms
	if h > (maxTimestampMS-remainder)/hourMS {
		return 0, false
	}
	return int64(h*hourMS + remainder), true
}
