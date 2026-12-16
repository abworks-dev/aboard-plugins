package outline_test

import (
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"github.com/abworks-dev/aboard-host/pluginsdk/testkit"
	"github.com/abworks-dev/aboard-plugins/examples/outline"
)

func TestOutline(t *testing.T) {
	docs := []sdk.Document{{ID: "a@2", Title: "借阅规则", Body: "关于借阅"}, {ID: "b@1", Body: "📕\n  • 借阅期限\n借阅"}, {ID: "c@3", Body: "* 借阅"}}
	full := sdk.Input{Query: "借阅", Documents: docs}
	a := sdk.Match{Index: 0, Score: 1, Title: &sdk.Span{Start: 0, End: 6}}
	b := sdk.Match{Index: 1, Score: 1, Body: &sdk.Span{Start: 11, End: 17}}
	c := sdk.Match{Index: 2, Score: 1, Body: &sdk.Span{Start: 2, End: 8}}
	body := full
	body.Settings = []sdk.Setting{{Key: "scope", Value: "仅正文"}}
	title := full
	title.Settings = []sdk.Setting{{Key: "scope", Value: "仅标题"}}
	testkit.Check(t, outline.Plugin(),
		testkit.Case{Name: "multibyte", Input: full, Want: []sdk.Match{a, b, c}},
		testkit.Case{Name: "body", Input: body, Want: []sdk.Match{b, c}},
		testkit.Case{Name: "title", Input: title, Want: []sdk.Match{a}},
		testkit.Case{Name: "miss", Input: sdk.Input{Query: "期限", Documents: docs}})
}
