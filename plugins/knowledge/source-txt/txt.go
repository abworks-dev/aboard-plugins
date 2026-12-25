package attachmenttxt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	maxInputBytes = 16 << 20
	maxTextBytes  = 32 << 20
	maxUnits      = 50000
	maxBlockLines = 200
	maxBlockBytes = 64 << 10
)

var (
	ErrInvalidTXT     = errors.New("invalid UTF-8 plain text")
	ErrInvalidBudget  = errors.New("invalid TXT parse budget")
	ErrBudgetExceeded = errors.New("TXT parse budget exceeded")
)

// Budget bounds input bytes and unit count within the Knowledge ceilings.
type Budget struct {
	MaxBytes int
	MaxUnits int
}

// Document binds parsed plain-text blocks to the exact original raw bytes.
type Document struct {
	InputSHA256 string
	InputBytes  int
	Units       []Unit
}

type Unit struct {
	ID       string
	Text     string
	Location LineLocation
}

// LineLocation identifies exact 1-based line numbers and raw UTF-8 byte offsets.
type LineLocation struct {
	StartLine int
	EndLine   int
	StartByte int
	EndByte   int
}

func (l LineLocation) Range() string {
	return fmt.Sprintf("L%d-L%d;bytes=%d:%d", l.StartLine, l.EndLine, l.StartByte, l.EndByte)
}

type rawLine struct {
	number    int
	startByte int
	endByte   int
	text      string
}

// ParseTXT splits UTF-8 plain text into deterministic paragraph blocks with
// exact 1-based line ranges and raw byte spans. It handles UTF-8 BOM, LF, CRLF,
// and CR line endings without mutating the hashed original bytes.
func ParseTXT(ctx context.Context, raw []byte, budget Budget) (Document, error) {
	if ctx == nil {
		return Document{}, ErrInvalidTXT
	}
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	if budget.MaxBytes < 1 || budget.MaxUnits < 1 {
		return Document{}, ErrInvalidBudget
	}
	if len(raw) == 0 {
		return Document{}, ErrInvalidTXT
	}
	if len(raw) > min(budget.MaxBytes, maxInputBytes) {
		return Document{}, ErrBudgetExceeded
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return Document{}, ErrInvalidTXT
	}

	offset := 0
	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		offset = 3
	}

	unitLimit := min(budget.MaxUnits, maxUnits)
	var units []Unit
	var totalTextBytes int

	var blockText strings.Builder
	blockStartLine, blockEndLine := 0, 0
	blockStartByte, blockEndByte := 0, 0
	blockLines := 0

	flushBlock := func() error {
		if blockLines == 0 {
			return nil
		}
		text := blockText.String()
		blockText.Reset()
		sl, el, sb, eb := blockStartLine, blockEndLine, blockStartByte, blockEndByte
		blockStartLine, blockEndLine, blockStartByte, blockEndByte, blockLines = 0, 0, 0, 0, 0
		if strings.TrimSpace(text) == "" {
			return nil
		}
		if len(units)+1 > unitLimit {
			return ErrBudgetExceeded
		}
		if totalTextBytes+len(text) > maxTextBytes {
			return ErrBudgetExceeded
		}
		totalTextBytes += len(text)
		units = append(units, Unit{
			ID:   fmt.Sprintf("block-%06d", len(units)+1),
			Text: text,
			Location: LineLocation{
				StartLine: sl,
				EndLine:   el,
				StartByte: sb,
				EndByte:   eb,
			},
		})
		return nil
	}

	lineNum := 0
	for offset < len(raw) {
		if err := ctx.Err(); err != nil {
			return Document{}, err
		}
		lineNum++
		lineStart := offset
		contentEnd := offset
		for contentEnd < len(raw) && raw[contentEnd] != '\n' && raw[contentEnd] != '\r' {
			contentEnd++
		}
		next := contentEnd
		if next < len(raw) {
			if raw[next] == '\r' && next+1 < len(raw) && raw[next+1] == '\n' {
				next += 2
			} else {
				next++
			}
		}
		line := rawLine{
			number:    lineNum,
			startByte: lineStart,
			endByte:   contentEnd,
			text:      string(raw[lineStart:contentEnd]),
		}
		offset = next

		if strings.TrimSpace(line.text) == "" {
			if err := flushBlock(); err != nil {
				return Document{}, err
			}
			continue
		}
		// Split oversized single-line or long paragraph deterministically on line boundaries.
		added := len(line.text)
		if blockLines > 0 {
			added++ // LF separator
		}
		if blockLines > 0 && (blockLines >= maxBlockLines || blockText.Len()+added > maxBlockBytes) {
			if err := flushBlock(); err != nil {
				return Document{}, err
			}
		}
		if blockLines == 0 {
			blockStartLine = line.number
			blockStartByte = line.startByte
		} else {
			blockText.WriteByte('\n')
		}
		blockText.WriteString(line.text)
		blockEndLine = line.number
		blockEndByte = line.endByte
		blockLines++
	}
	if err := flushBlock(); err != nil {
		return Document{}, err
	}
	if len(units) == 0 {
		return Document{}, fmt.Errorf("%w: no indexable text", ErrInvalidTXT)
	}
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	sum := sha256.Sum256(raw)
	return Document{
		InputSHA256: hex.EncodeToString(sum[:]),
		InputBytes:  len(raw),
		Units:       units,
	}, nil
}
