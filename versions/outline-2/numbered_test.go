package outline_test

import (
	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"github.com/abworks-dev/aboard-host/pluginsdk/testkit"
	"github.com/abworks-dev/aboard-plugins/examples/outline"
	"testing"
)

func TestNumbered(t *testing.T) {
	r := outline.Plugin()
	if r.Manifest.Package.Version != "2.0.0" {
		t.Fatal("wrong version")
	}
	testkit.Check(t, r, testkit.Case{Name: "numbers", Input: sdk.Input{Query: "借阅", Documents: []sdk.Document{{ID: "1", Body: "12. 借阅"}, {ID: "2", Body: "2) 借阅"}, {ID: "3", Body: "2.借阅"}}}, Want: []sdk.Match{{Index: 0, Score: 1, Body: &sdk.Span{Start: 4, End: 10}}, {Index: 1, Score: 1, Body: &sdk.Span{Start: 3, End: 9}}}})
}
