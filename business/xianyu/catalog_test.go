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
	stock := spec.Tables[2].Fields[0]
	if !stock.Unique || stock.Relation != spec.Tables[1].ID || spec.Tables[1].Fields[1].Relation != spec.Tables[0].ID || spec.Pages[4].Group != "status" {
		t.Fatal("broken application links")
	}
	if _, err := app.Invoke(t.Context(), sdk.Input{Query: "other", Documents: []sdk.Document{{ID: "test@1", Body: "example"}}}); err == nil {
		t.Fatal("accepted document processing")
	}
}
