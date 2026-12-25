package attachmentvtt

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const sampleVTT = "WEBVTT\n\nintro\n00:00:00.500 --> 00:00:02.000\n售后校验\n\n" +
	"00:03.000 --> 00:04.250\n退款条款\n"

func TestParseVTTPreservesOriginalDigestAndCueLocation(t *testing.T) {
	raw := []byte(sampleVTT)
	original := bytes.Clone(raw)
	doc, err := ParseVTT(context.Background(), raw, Budget{MaxBytes: 95, MaxCues: 2})
	if err != nil {
		t.Fatal(err)
	}
	want := Document{
		InputSHA256: "49cc6efcc09ed4c9ac357e1633858f87bc4280b9b459c0a233b8fc53a1f422f4",
		InputBytes:  95,
		Units: []Unit{
			{ID: "cue-000001", Text: "售后校验", Location: CueLocation{CueOccurrence: 1, CueID: "intro", StartMS: 500, EndMS: 2000}},
			{ID: "cue-000002", Text: "退款条款", Location: CueLocation{CueOccurrence: 2, StartMS: 3000, EndMS: 4250}},
		},
	}
	if !reflect.DeepEqual(doc, want) || !bytes.Equal(raw, original) {
		t.Fatal("WebVTT parse changed input bytes, cue text, or provenance")
	}
}

func TestParseVTTMultilingualNotesAndPlainTextEscapes(t *testing.T) {
	raw := []byte("\ufeffWEBVTT transcript\r\rNOTE editorial comment\rnot a cue\r\r" +
		"STYLE reading\r00:01.000 --> 00:02.000\rمرحباً &amp; café\r中文 🙂\r\r" +
		"00:01.900 --> 00:02.750\r안녕하세요 &lt;3")
	doc, err := ParseVTT(context.Background(), raw, Budget{MaxBytes: len(raw), MaxCues: 2})
	if err != nil {
		t.Fatal(err)
	}
	want := []Unit{
		{ID: "cue-000001", Text: "مرحباً & café\n中文 🙂", Location: CueLocation{CueOccurrence: 1, CueID: "STYLE reading", StartMS: 1000, EndMS: 2000}},
		{ID: "cue-000002", Text: "안녕하세요 <3", Location: CueLocation{CueOccurrence: 2, StartMS: 1900, EndMS: 2750}},
	}
	if !reflect.DeepEqual(doc.Units, want) || doc.InputBytes != len(raw) {
		t.Fatal("WebVTT parse changed original cue order, overlapping times, or multilingual text")
	}
}

func TestParseVTTRejectsInvalidAndUnsupportedInput(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  error
	}{
		{"invalid signature", "WEBVTTfragment\n\n00:00.000 --> 00:01.000\ncue", ErrInvalidVTT},
		{"SRT signature", "1\n00:00:00,000 --> 00:00:01,000\ncue", ErrInvalidVTT},
		{"SRT time", "WEBVTT\n\n00:00:00,000 --> 00:00:01,000\ncue", ErrInvalidVTT},
		{"empty document", "WEBVTT\n\n", ErrInvalidVTT},
		{"empty cue", "WEBVTT\n\n00:00.000 --> 00:01.000\n\n", ErrInvalidVTT},
		{"minutes out of range", "WEBVTT\n\n60:00.000 --> 01:00:01.000\ncue", ErrInvalidVTT},
		{"seconds out of range", "WEBVTT\n\n00:60.000 --> 01:01.000\ncue", ErrInvalidVTT},
		{"arrow spacing", "WEBVTT\n\n00:00.000-->00:01.000\ncue", ErrInvalidVTT},
		{"zero length cue", "WEBVTT\n\n00:01.000 --> 00:01.000\ncue", ErrInvalidVTT},
		{"timestamp overflow", "WEBVTT\n\n00:00.000 --> 2501999792:59:00.992\ncue", ErrInvalidVTT},
		{"earlier cue", sampleVTT + "\n00:00.000 --> 00:01.000\ncue", ErrInvalidVTT},
		{"missing separator", sampleVTT + "00:05.000 --> 00:06.000\ncue", ErrInvalidVTT},
		{"note swallows cue", "WEBVTT\n\nNOTE\n00:00.000 --> 00:01.000\ncue", ErrInvalidVTT},
		{"invalid UTF-8", sampleVTT + "\xff", ErrInvalidVTT},
		{"NUL", sampleVTT + "\x00", ErrInvalidVTT},
		{"header timestamp map", "WEBVTT\nX-TIMESTAMP-MAP=LOCAL:00:00:00.000,MPEGTS:900000\n\n00:00.000 --> 00:01.000\ncue", ErrUnsupportedVTT},
		{"style block", "WEBVTT\n\nSTYLE\n::cue { color: lime }\n\n00:00.000 --> 00:01.000\ncue", ErrUnsupportedVTT},
		{"region block", "WEBVTT\n\nREGION\nid:main\n\n00:00.000 --> 00:01.000\ncue", ErrUnsupportedVTT},
		{"cue settings", "WEBVTT\n\n00:00.000 --> 00:01.000 align:start\ncue", ErrUnsupportedVTT},
		{"markup", "WEBVTT\n\n00:00.000 --> 00:01.000\n<v speaker>cue", ErrUnsupportedVTT},
		{"unknown escape", "WEBVTT\n\n00:00.000 --> 00:01.000\n&unknown;", ErrUnsupportedVTT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := ParseVTT(context.Background(), []byte(tc.input), Budget{MaxBytes: 1024, MaxCues: 4})
			if !errors.Is(err, tc.want) || !reflect.DeepEqual(doc, Document{}) {
				t.Fatalf("expected %v and no partial result, got %v", tc.want, err)
			}
		})
	}
}

func TestParseVTTEnforcesBudgetsAndCancellation(t *testing.T) {
	raw := []byte(sampleVTT)
	for _, budget := range []Budget{
		{MaxBytes: len(raw) - 1, MaxCues: 2},
		{MaxBytes: len(raw), MaxCues: 1},
	} {
		if doc, err := ParseVTT(context.Background(), raw, budget); !errors.Is(err, ErrBudgetExceeded) || !reflect.DeepEqual(doc, Document{}) {
			t.Fatalf("expected budget rejection and no result, got %v", err)
		}
	}
	large := []byte("WEBVTT\n\n00:00.000 --> 00:01.000\n" + strings.Repeat("a", maxTextBytes+1))
	if _, err := ParseVTT(context.Background(), large, Budget{MaxBytes: len(large), MaxCues: 1}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected text budget rejection, got %v", err)
	}
	if _, err := ParseVTT(context.Background(), raw, Budget{}); !errors.Is(err, ErrInvalidBudget) {
		t.Fatalf("expected invalid budget rejection, got %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if doc, err := ParseVTT(ctx, raw, Budget{MaxBytes: len(raw), MaxCues: 2}); !errors.Is(err, context.Canceled) || !reflect.DeepEqual(doc, Document{}) {
		t.Fatalf("expected cancellation and no result, got %v", err)
	}
}

func TestParseVTTCalibratedCueCeilingAndFailClosed(t *testing.T) {
	buildCues := func(n int) []byte {
		var b strings.Builder
		b.Grow(16 + n*32)
		b.WriteString("WEBVTT\n\n")
		for i := 0; i < n; i++ {
			b.WriteString("00:00.000 --> 00:01.000\nc\n\n")
		}
		return []byte(b.String())
	}
	raw25k := buildCues(25000)
	doc25k, err := ParseVTT(context.Background(), raw25k, Budget{MaxBytes: len(raw25k), MaxCues: maxCues})
	if err != nil || len(doc25k.Units) != 25000 {
		t.Fatalf("expected 25000 VTT cues, got len=%d err=%v", len(doc25k.Units), err)
	}
	raw50001 := buildCues(maxCues + 1)
	if _, err := ParseVTT(context.Background(), raw50001, Budget{MaxBytes: len(raw50001), MaxCues: maxCues + 10}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded for >50000 VTT cues, got %v", err)
	}
}
