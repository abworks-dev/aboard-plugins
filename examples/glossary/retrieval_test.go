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
	in := sdk.Input{Query: "CPU", Documents: []sdk.Document{{ID: "synthetic", Body: "12. CPU: example"}}}
	hits, err := plugin.Invoke(t.Context(), in)
	if err != nil || Release == "1.0.0" && len(hits) != 0 || Release == "1.1.0" && (len(hits) != 1 || hits[0].Body == nil || hits[0].Body.Start != 4) {
		t.Fatal("numbered entry mismatch", err)
	}
}
