package wiki

import (
	"context"
	"errors"
	"strings"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
)

func TestScopeAndIndex(t *testing.T) {
	r := Plugin()
	if !r.Manifest.KnowledgeBundle() || r.Validate() != nil {
		t.Fatal("missing application")
	}
	for _, tc := range []struct{ query, unit, mode, scope, want string }{
		{"保修 价格", "按段落", "全部词项", "仅正文", ""},
		{"保修 价格", "整篇正文", "全部词项", "仅正文", "保"},
		{"保修 价格", "整篇正文", "原文短语", "仅正文", ""},
		{"价格", "按段落", "任一词项", "仅标题", "价格"},
		{"📘", "按段落", "原文短语", "仅正文", "📘"},
		{"price", "整篇正文", "全部词项", "仅正文", "PRICE"},
	} {
		d := sdk.Document{ID: "one", Title: "价格", Body: "📘保修\r\n价格 PRICE"}
		hits, err := r.Invoke(context.Background(), sdk.Input{Query: tc.query, Documents: []sdk.Document{d}, Settings: []sdk.Setting{
			{Key: "index", Value: tc.unit}, {Key: "scope", Value: tc.scope}, {Key: "match", Value: tc.mode},
		}})
		if err != nil || (len(hits) == 0) != (tc.want == "") {
			t.Fatal(tc, hits, err)
		}
		if tc.want != "" {
			span, text := hits[0].Body, d.Body
			if tc.scope == "仅标题" {
				span, text = hits[0].Title, d.Title
			}
			if span == nil || text[span.Start:span.End] != tc.want {
				t.Fatal(tc, span)
			}
		}
	}
}

func TestIsolationAndRefusals(t *testing.T) {
	r := Plugin()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	in := sdk.Input{Query: "借阅", Documents: []sdk.Document{{ID: "one", Body: "借阅"}, {ID: "two", Body: "借阅"}}}
	if hits, err := r.Invoke(ctx, in); !errors.Is(err, context.Canceled) || len(hits) != 0 {
		t.Fatal("cancelled")
	}
	ctx = context.Background()
	if hits, err := r.Invoke(ctx, in); err != nil || len(hits) != 2 || hits[0].Index != 0 {
		t.Fatal("tie", err)
	}
	in.Documents = []sdk.Document{{ID: "one", Body: "别的资料"}}
	if hits, err := r.Invoke(ctx, in); err != nil || len(hits) != 0 {
		t.Fatal("stale index")
	}
	in.Documents[0].Body = strings.Repeat("借阅\n", 65537)
	if hits, err := r.Invoke(ctx, in); err == nil || len(hits) != 0 {
		t.Fatal("partial results")
	}
	in.Settings = []sdk.Setting{{Key: "index", Value: "unknown"}}
	if _, err := r.Invoke(ctx, in); err == nil {
		t.Fatal("unknown settings")
	}
}
