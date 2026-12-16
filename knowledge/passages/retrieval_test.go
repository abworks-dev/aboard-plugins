package passages

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"github.com/abworks-dev/aboard-host/pluginsdk/testkit"
)

func TestPassagesTestKit(t *testing.T) {
	testkit.Check(t, Plugin(),
		testkit.Case{
			Name: "body-original-offset",
			Input: sdk.Input{
				Query: "LOAN",
				Documents: []sdk.Document{{
					ID: "a@1", Title: "unrelated",
					Body: "\r\n  loan\r\n",
				}},
				Settings: []sdk.Setting{{Key: "scope", Value: "仅正文"}},
			},
			Want: []sdk.Match{{
				Index: 0, Score: 1e-6,
				Body: &sdk.Span{Start: 4, End: 8},
			}},
		},
		testkit.Case{
			Name: "title-only",
			Input: sdk.Input{
				Query: "loan",
				Documents: []sdk.Document{{
					ID: "a@1", Title: "loan", Body: "loan loan loan",
				}},
				Settings: []sdk.Setting{{Key: "scope", Value: "仅标题"}},
			},
			Want: []sdk.Match{{
				Index: 0, Score: 1e-6,
				Title: &sdk.Span{Start: 0, End: 4},
			}},
		},
		testkit.Case{
			Name: "no-match",
			Input: sdk.Input{
				Query:     "missing",
				Documents: []sdk.Document{{ID: "a@1", Body: "loan"}},
			},
		},
	)
}

func TestPassagesBM25AndBestLine(t *testing.T) {
	in := sdk.Input{
		Query: " loan\tLOAN \n",
		Documents: []sdk.Document{
			{ID: "a@1", Body: "loan loan\nloan"},
			{ID: "b@1", Body: "other"},
			{ID: "c@1", Body: "extra"},
			{ID: "d@1", Body: "different"},
		},
		Settings: []sdk.Setting{{Key: "scope", Value: "仅正文"}},
	}
	got, err := search(t.Context(), in)
	// Five paragraphs, two containing loan; average token length is 6/5.
	idf := math.Log((5.0 - 2 + .5) / (2 + .5))
	want := idf * 2 * 2.2 / (2 + 1.2*(1-.75+.75*2/(6.0/5)))
	if err != nil || len(got) != 1 || got[0].Index != 0 ||
		got[0].Body == nil || *got[0].Body != (sdk.Span{Start: 0, End: 4}) ||
		got[0].Title != nil || math.Abs(got[0].Score-want) > 1e-14 {
		t.Fatal("wrong paragraph rank", got, err)
	}
}

func TestPassagesUnicodeOffsetsAndLineEndings(t *testing.T) {
	for _, ending := range []string{"\n", "\r\n", "\r"} {
		body := "📕" + ending + ending + "  借阅规则"
		got, err := search(t.Context(), sdk.Input{
			Query:     "借\t阅",
			Documents: []sdk.Document{{ID: "a@2", Body: body}},
			Settings:  []sdk.Setting{{Key: "scope", Value: "仅正文"}},
		})
		start := strings.Index(body, "借")
		if err != nil || len(got) != 1 || got[0].Body == nil ||
			*got[0].Body != (sdk.Span{Start: start, End: start + len("借")}) ||
			got[0].Title != nil {
			t.Fatal("lost original UTF-8 position", ending, got, err)
		}
	}
	got, err := search(t.Context(), sdk.Input{
		Query:     "k",
		Documents: []sdk.Document{{ID: "a", Body: "K"}},
	})
	if err != nil || len(got) != 1 || got[0].Body == nil ||
		*got[0].Body != (sdk.Span{Start: 0, End: len("K")}) {
		t.Fatal("case folding changed source width", got, err)
	}
}

func TestPassagesStableTiesAndScopeIsolation(t *testing.T) {
	docs := []sdk.Document{
		{ID: "a@1", Title: "loan", Body: "loan"},
		{ID: "a@2", Title: "loan", Body: "loan"},
	}
	full, err := search(t.Context(), sdk.Input{Query: "loan", Documents: docs})
	if err != nil || len(full) != 2 || full[0].Index != 0 || full[1].Index != 1 {
		t.Fatal("unstable document tie", full, err)
	}
	for _, match := range full {
		if match.Title == nil || match.Body != nil {
			t.Fatal("equal units must retain title, not combine fields", match)
		}
	}
	for _, scope := range []string{"仅标题", "仅正文"} {
		got, err := search(t.Context(), sdk.Input{
			Query: "loan", Documents: docs,
			Settings: []sdk.Setting{{Key: "scope", Value: scope}},
		})
		if err != nil || len(got) != 2 {
			t.Fatal(got, err)
		}
		for _, match := range got {
			if scope == "仅标题" && (match.Title == nil || match.Body != nil) {
				t.Fatal("body escaped title scope")
			}
			if scope == "仅正文" && (match.Body == nil || match.Title != nil) {
				t.Fatal("title escaped body scope")
			}
		}
	}
	one, err := search(t.Context(), sdk.Input{
		Query: "loan", Documents: docs[:1],
	})
	if err != nil || len(one) != 1 || one[0].Index != 0 {
		t.Fatal("second invocation did not isolate its input", one, err)
	}
	miss, err := search(t.Context(), sdk.Input{
		Query:     "loan",
		Documents: []sdk.Document{{ID: "a@1", Body: "different"}},
	})
	if err != nil || len(miss) != 0 {
		t.Fatal("previous invocation leaked", miss, err)
	}
}

type cancellingContext struct {
	context.Context
	cancel context.CancelFunc
	calls  int
}

func (c *cancellingContext) Err() error {
	c.calls++
	if c.calls == 100 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestPassagesCancellation(t *testing.T) {
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := &cancellingContext{Context: base, cancel: cancel}
	got, err := search(ctx, sdk.Input{
		Query: "loan",
		Documents: []sdk.Document{{
			ID: "a@1", Body: strings.Repeat("loan rule ", 1000),
		}},
	})
	if !errors.Is(err, context.Canceled) || len(got) != 0 {
		t.Fatal("cancelled invocation published partial matches", got, err)
	}
}

func TestPassagesInvalidInputAndNoTerms(t *testing.T) {
	for _, in := range []sdk.Input{
		{Query: " \t\n"},
		{Query: "!!!"},
		{Query: string([]byte{0xff})},
		{Query: "loan", Documents: []sdk.Document{{ID: "a", Body: string([]byte{0xff})}}},
		{Query: "loan", Settings: []sdk.Setting{{Key: "scope", Value: "unknown"}}},
	} {
		got, err := search(t.Context(), in)
		if err == nil || len(got) != 0 {
			t.Fatal("invalid input accepted", got, err)
		}
	}
	got, err := search(t.Context(), sdk.Input{
		Query:     "loan",
		Documents: []sdk.Document{{ID: "a", Body: " \n\t\r\n"}},
	})
	if err != nil || len(got) != 0 {
		t.Fatal("blank paragraphs produced a hit", got, err)
	}
}

func TestPassagesDeterministic(t *testing.T) {
	in := sdk.Input{
		Query: "loan rare",
		Documents: []sdk.Document{
			{ID: "a@1", Body: "loan rare"},
			{ID: "b@1", Body: "rare\nloan loan"},
		},
	}
	first, err := search(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		next, err := search(t.Context(), in)
		if err != nil || !reflect.DeepEqual(first, next) {
			t.Fatal("nondeterministic scoring or spans", next, err)
		}
	}
}

func TestPassagesBestHanSpan(t *testing.T) {
	body := "待办：借书\r\n📚 续借期限 续借期限\n\n新读者请先核对姓名"
	answers, err := Plugin().Invoke(t.Context(), sdk.Input{Query: "续借期限", Documents: []sdk.Document{{ID: "a@2", Body: body}}})
	if err != nil || len(answers) != 1 || answers[0].Body == nil || answers[0].Body.Start != strings.Index(body, "续借期限") || answers[0].Body.End != strings.Index(body, "续借期限")+len("续借期限") {
		t.Fatal("expected original phrase offset", err)
	}
}
