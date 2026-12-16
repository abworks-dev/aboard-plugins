package glossary

import (
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
)

func TestGlossary(t *testing.T) {
	plugin := Plugin()
	if plugin.Validate() != nil || plugin.Manifest.Extensions.Node != "search" || plugin.Manifest.Extensions.Tool != "none" {
		t.Fatal("invalid declaration")
	}
	s := plugin.Manifest.Extensions.Model.Spec()
	if Release == "2.0.0" && (s.Layout != "cards" || s.FromVersion != "1.1.0" || len(s.Fields) != 3) || Release == "2.1.0" && (s.Layout != "table" || s.FromVersion != "2.0.0" || len(s.Fields) != 4 || s.Fields[0].From != "category") {
		t.Fatal("wrong version mapping")
	}
	in := sdk.Input{Query: "CPU", Documents: []sdk.Document{{ID: "synthetic", Body: "12. CPU: example"}}}
	hits, err := plugin.Invoke(t.Context(), in)
	if err != nil || (len(hits) != 1 || hits[0].Body == nil || hits[0].Body.Start != 4) {
		t.Fatal("numbered entry mismatch", err)
	}
}
