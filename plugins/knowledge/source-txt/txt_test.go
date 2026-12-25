package attachmenttxt

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestParseTXTPreservesExactLineAndByteRanges(t *testing.T) {
	raw := []byte("\xef\xbb\xbf第一段第一行\r\n第一段第二行\r\n\r\nSecond paragraph\nLine 5\n")
	doc, err := ParseTXT(context.Background(), raw, Budget{MaxBytes: len(raw), MaxUnits: 10})
	if err != nil {
		t.Fatalf("ParseTXT failed: %v", err)
	}
	if doc.InputBytes != len(raw) || len(doc.Units) != 2 {
		t.Fatalf("unexpected document summary: %+v", doc)
	}
	u0, u1 := doc.Units[0], doc.Units[1]
	if u0.ID != "block-000001" || u0.Text != "第一段第一行\n第一段第二行" ||
		u0.Location.StartLine != 1 || u0.Location.EndLine != 2 || u0.Location.StartByte != 3 {
		t.Fatalf("unexpected first unit: %+v", u0)
	}
	if u1.ID != "block-000002" || u1.Text != "Second paragraph\nLine 5" ||
		u1.Location.StartLine != 4 || u1.Location.EndLine != 5 {
		t.Fatalf("unexpected second unit: %+v", u1)
	}
	// Verify raw byte spans reconstruct normalized text exactly.
	for _, u := range doc.Units {
		slice := string(raw[u.Location.StartByte:u.Location.EndByte])
		normalized := strings.ReplaceAll(strings.ReplaceAll(slice, "\r\n", "\n"), "\r", "\n")
		if normalized != u.Text {
			t.Fatalf("unit %s byte span mismatch: got %q want %q", u.ID, normalized, u.Text)
		}
	}
}

func TestParseTXTRejectsInvalidInputsAndBudgets(t *testing.T) {
	cases := []struct {
		name   string
		raw    []byte
		budget Budget
		want   error
	}{
		{"empty", []byte{}, Budget{MaxBytes: 16, MaxUnits: 4}, ErrInvalidTXT},
		{"whitespace-only", []byte("   \r\n\t\n"), Budget{MaxBytes: 16, MaxUnits: 4}, ErrInvalidTXT},
		{"invalid-utf8", []byte("hello\xffworld"), Budget{MaxBytes: 16, MaxUnits: 4}, ErrInvalidTXT},
		{"nul-byte", []byte("hello\x00world"), Budget{MaxBytes: 16, MaxUnits: 4}, ErrInvalidTXT},
		{"byte-budget", []byte("hello world"), Budget{MaxBytes: 5, MaxUnits: 4}, ErrBudgetExceeded},
		{"unit-budget", []byte("a\n\nb\n"), Budget{MaxBytes: 16, MaxUnits: 1}, ErrBudgetExceeded},
		{"zero-budget", []byte("a"), Budget{MaxBytes: 0, MaxUnits: 1}, ErrInvalidBudget},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseTXT(context.Background(), tc.raw, tc.budget); !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
		})
	}
}

func TestParseTXTSplitsLargeParagraphAndHonorsCancellation(t *testing.T) {
	var b strings.Builder
	for i := 0; i < maxBlockLines+5; i++ {
		b.WriteString("line\n")
	}
	raw := []byte(b.String())
	doc, err := ParseTXT(context.Background(), raw, Budget{MaxBytes: len(raw), MaxUnits: 10})
	if err != nil || len(doc.Units) != 2 || doc.Units[0].Location.EndLine != maxBlockLines || doc.Units[1].Location.StartLine != maxBlockLines+1 {
		t.Fatalf("unexpected split: len=%d err=%v", len(doc.Units), err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ParseTXT(ctx, raw, Budget{MaxBytes: len(raw), MaxUnits: 10}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestParseTXTMultiMBHighUnitsAndOversizeFailClosed(t *testing.T) {
	// 1. 10 MiB plain-text manual parses cleanly within 16 MiB ceiling.
	para := strings.Repeat("Manual paragraph content for knowledge parsing verification. ", 40) + "\n\n"
	repeats := (10 << 20) / len(para)
	raw10MB := []byte(strings.Repeat(para, repeats))
	doc10MB, err := ParseTXT(context.Background(), raw10MB, Budget{MaxBytes: maxInputBytes, MaxUnits: maxUnits})
	if err != nil || len(doc10MB.Units) != repeats {
		t.Fatalf("expected 10 MiB TXT parse (%d units), got len=%d err=%v", repeats, len(doc10MB.Units), err)
	}

	// 2. 25,000 units (> old 20,000 ceiling, <= 50,000) parses cleanly.
	raw25k := []byte(strings.Repeat("x\n\n", 25000))
	doc25k, err := ParseTXT(context.Background(), raw25k, Budget{MaxBytes: maxInputBytes, MaxUnits: maxUnits})
	if err != nil || len(doc25k.Units) != 25000 {
		t.Fatalf("expected 25000 units, got len=%d err=%v", len(doc25k.Units), err)
	}

	// 3. Oversize > 16 MiB fails closed even if caller passes a larger budget.
	oversize := make([]byte, maxInputBytes+1)
	for i := range oversize {
		oversize[i] = 'a'
	}
	if _, err := ParseTXT(context.Background(), oversize, Budget{MaxBytes: maxInputBytes * 2, MaxUnits: maxUnits}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded for >16 MiB TXT, got %v", err)
	}
}
