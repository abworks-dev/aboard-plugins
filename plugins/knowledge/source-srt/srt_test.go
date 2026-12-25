package attachmentsource

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const sampleSRT = "1\r\n00:00:00,000 --> 00:00:01,200\r\n售后校验\r\n\r\n" +
	"2\r\n00:00:01,200 --> 00:00:02,400\r\n退款条款\r\n"

func TestParseSRTPreservesInputAndLocations(t *testing.T) {
	raw := []byte(sampleSRT)
	original := bytes.Clone(raw)
	doc, err := ParseSRT(context.Background(), raw, Budget{MaxBytes: 98, MaxCues: 2})
	if err != nil {
		t.Fatal(err)
	}
	want := Document{
		InputSHA256: "5158457f0e9c4ed0ed12ceaa6fb6faeba576977f3bae958c24bcd194e9e53fd5",
		InputBytes:  98,
		Units: []Unit{
			{ID: "cue-000001", Text: "售后校验", Location: CueLocation{CueOccurrence: 1, CueID: "1", StartMS: 0, EndMS: 1200}},
			{ID: "cue-000002", Text: "退款条款", Location: CueLocation{CueOccurrence: 2, CueID: "2", StartMS: 1200, EndMS: 2400}},
		},
	}
	if !reflect.DeepEqual(doc, want) || !bytes.Equal(raw, original) {
		t.Fatal("SRT parse changed source bytes, provenance, cue text, or location")
	}
}

func TestParseSRTKeepsFileOrderWithDuplicateIDs(t *testing.T) {
	raw := []byte("\ufeff007\n00:00:02,000 --> 00:00:04,005\nfirst line\nsecond line\n\n" +
		"007\n00:00:01,000 --> 00:00:03,001\nsecond cue")
	doc, err := ParseSRT(context.Background(), raw, Budget{MaxBytes: len(raw), MaxCues: 2})
	if err != nil {
		t.Fatal(err)
	}
	want := []Unit{
		{ID: "cue-000001", Text: "first line\nsecond line", Location: CueLocation{CueOccurrence: 1, CueID: "007", StartMS: 2000, EndMS: 4005}},
		{ID: "cue-000002", Text: "second cue", Location: CueLocation{CueOccurrence: 2, CueID: "007", StartMS: 1000, EndMS: 3001}},
	}
	if !reflect.DeepEqual(doc.Units, want) || doc.InputBytes != len(raw) {
		t.Fatal("SRT parse lost cue identifiers, file order, or multiline text")
	}
}

func TestParseSRTRejectsInvalidInput(t *testing.T) {
	const validCue = "1\n00:00:00,000 --> 00:00:01,200\ncaption"
	for _, tc := range []struct {
		name  string
		input string
	}{
		{"empty", ""},
		{"webvtt header", "WEBVTT\n\n" + validCue},
		{"vtt timing in second cue", validCue + "\n\n2\n00:00:00.001 --> 00:00:01.200\ncaption"},
		{"missing separator", validCue + "\n2\n00:00:01,200 --> 00:00:02,400\ncaption"},
		{"missing separator before vtt timing", validCue + "\n00:01.200 --> 00:02.400\ncaption"},
		{"missing timing", "1\ncaption"},
		{"non numeric cue id", "cue-1\n00:00:00,000 --> 00:00:00,001\ncaption"},
		{"missing cue text", "1\n00:00:00,000 --> 00:00:00,001\n\n"},
		{"minute out of range", "1\n00:60:00,000 --> 01:00:00,001\ncaption"},
		{"second out of range", "1\n00:00:60,000 --> 00:01:00,001\ncaption"},
		{"reversed time", "1\n00:00:00,002 --> 00:00:00,001\ncaption"},
		{"zero length cue", "1\n00:00:00,001 --> 00:00:00,001\ncaption"},
		{"time exceeds safe integer range", "1\n00:00:00,000 --> 2501999792:59:00,992\ncaption"},
		{"invalid utf8", validCue + "\xff"},
		{"nul", validCue + "\x00"},
		{"bare carriage return", validCue + "\r"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := ParseSRT(context.Background(), []byte(tc.input), Budget{MaxBytes: 1024, MaxCues: 4})
			if !errors.Is(err, ErrInvalidSRT) || !reflect.DeepEqual(doc, Document{}) {
				t.Fatalf("expected an invalid SRT error and no result, got %v", err)
			}
		})
	}
}

func TestParseSRTChecksBudgetAndCancellation(t *testing.T) {
	raw := []byte(sampleSRT)
	for _, budget := range []Budget{
		{MaxBytes: len(raw) - 1, MaxCues: 2},
		{MaxBytes: len(raw), MaxCues: 1},
	} {
		doc, err := ParseSRT(context.Background(), raw, budget)
		if !errors.Is(err, ErrBudgetExceeded) || !reflect.DeepEqual(doc, Document{}) {
			t.Fatalf("expected budget rejection and no result, got %v", err)
		}
	}
	large := []byte("1\n00:00:00,000 --> 00:00:01,200\n" + strings.Repeat("a", maxTextBytes+1))
	if _, err := ParseSRT(context.Background(), large, Budget{MaxBytes: len(large), MaxCues: 1}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected text budget rejection, got %v", err)
	}
	if _, err := ParseSRT(context.Background(), raw, Budget{}); !errors.Is(err, ErrInvalidBudget) {
		t.Fatalf("expected invalid budget rejection, got %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	doc, err := ParseSRT(ctx, raw, Budget{MaxBytes: len(raw), MaxCues: 2})
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(doc, Document{}) {
		t.Fatalf("expected cancellation and no result, got %v", err)
	}
}

func TestParseSRTCalibratedCueCeilingAndFailClosed(t *testing.T) {
	buildCues := func(n int) []byte {
		var b strings.Builder
		b.Grow(n * 40)
		for i := 1; i <= n; i++ {
			fmt.Fprintf(&b, "%d\n00:00:00,000 --> 00:00:01,000\nc\n\n", i)
		}
		return []byte(b.String())
	}
	raw25k := buildCues(25000)
	doc25k, err := ParseSRT(context.Background(), raw25k, Budget{MaxBytes: len(raw25k), MaxCues: maxCues})
	if err != nil || len(doc25k.Units) != 25000 {
		t.Fatalf("expected 25000 SRT cues, got len=%d err=%v", len(doc25k.Units), err)
	}
	raw50001 := buildCues(maxCues + 1)
	if _, err := ParseSRT(context.Background(), raw50001, Budget{MaxBytes: len(raw50001), MaxCues: maxCues + 10}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded for >50000 SRT cues, got %v", err)
	}
}
