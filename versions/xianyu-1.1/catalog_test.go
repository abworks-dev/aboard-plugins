package xianyu

import (
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
)

func TestCatalog(t *testing.T) {
	app := Plugin()
	if err := app.Validate(); err != nil {
		t.Fatal(err)
	}
	spec := app.Manifest.Extensions.Business.Spec()
	if !spec.Advanced() || len(spec.Commands) != 3 || len(spec.Rules) != 1 || len(spec.Pages) != 6 || len(spec.Pages[5].Blocks) != 5 {
		t.Fatal("missing operations")
	}
	rule := spec.Rules[0]
	if rule.Threshold != 2 || rule.Command != spec.Commands[1].ID || spec.Commands[1].From[0] != "在售" || spec.Commands[1].To != "已下架" {
		t.Fatal("broken inventory rule")
	}
	stock := spec.Tables[2].Fields[0]
	if !stock.Unique || stock.Relation != spec.Tables[1].ID || spec.Tables[1].Fields[1].Relation != spec.Tables[0].ID || spec.Pages[4].Group != "status" {
		t.Fatal("broken application links")
	}
	if _, err := app.Invoke(t.Context(), sdk.Input{Query: "other", Documents: []sdk.Document{{ID: "test@1", Body: "example"}}}); err == nil {
		t.Fatal("accepted document processing")
	}
}
