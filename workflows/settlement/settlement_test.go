package settlement

import (
	"context"
	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"reflect"
	"strings"
	"testing"
)

func TestSettlement(t *testing.T) {
	for _, x := range [][4]string{
		{"1+1", "ok", "2", "2"}, {"(17.5)*3-2", "ok", "101/2", "50.5"}, {"(101/2)*(10000+500)/10000", "ok", "2121/40", "53.03"},
		{"(2121/40)/2", "ok", "2121/80", "26.51"}, {"-1/8", "ok", "-1/8", "-0.13"}, {"009.50 + 08", "ok", "35/2", "17.5"},
		{"1/(1-1)", "divisionByZero", "", ""}, {"1.2.3", "syntax", "", ""}, {"1+", "syntax", "", ""}, {"read(0)", "syntax", "", ""}, {strings.Repeat("-", 50) + "1", "limit", "", ""},
	} {
		a, err := calculate(context.Background(), sdk.Expression{Expression: x[0], Places: 2})
		if err != nil || !a.Valid(2) || a.Code != x[1] || a.Exact != x[2] || a.Decimal != x[3] {
			t.Fatalf("%s: %+v %v", x[0], a, err)
		}
	}
}
func TestWorkflow(t *testing.T) {
	if SourceDigest == "" {
		SourceDigest = strings.Repeat("a", 64)
	}
	m := Plugin().Manifest
	w, ok := m.Workflow()
	if !ok || !reflect.DeepEqual(w, Template(Version)) || !sdk.ComputeManifest(m) || m.SupportsCompute("tool") || !m.SupportsCompute("workflow") {
		t.Fatal("manifest")
	}
	if len(Template("1.0.0").Nodes) != 3 || len(Template("1.1.0").Nodes) != 4 {
		t.Fatal("version")
	}
}
