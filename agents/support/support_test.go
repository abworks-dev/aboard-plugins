package support

import (
	"context"
	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"testing"
)

func TestProfiles(t *testing.T) {
	for _, tc := range []struct {
		v, engine, tool, style string
		follow                 bool
	}{
		{"1.0.0", "pi", "", "brief", false}, {"1.1.0", "eino", "", "checklist", false}, {"1.1.0", "eino", "search_knowledge", "sources", false}, {"1.0.0", "pi", "read_resource_version", "sources", false}, {"1.1.0", "eino", "calculate", "amounts", false}, {"1.1.0", "eino", "", "follow-up", true},
		{"1.0.0", "pi", "calculate", "", false}, {"1.0.0", "eino", "", "", false}, {"1.1.0", "eino", "calculate", "", true}, {"1.1.0", "eino", "propose_resource_change", "", false}} {
		q := sdk.AdapterRequest{Runtime: tc.engine, Tools: []string{}, FollowUp: tc.follow}
		if tc.tool != "" {
			q.Tools = append(q.Tools, tc.tool)
		}
		plan, err := adapt(t.Context(), profile(tc.v), q)
		if (err == nil) != (tc.style != "") || plan.Style != tc.style || err == nil && !plan.Valid(q) {
			t.Fatal(tc)
		}
	}
}
func TestCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a := Plugin()
	if _, e := a.Adapt(ctx, sdk.AdapterRequest{Runtime: a.Manifest.Agent.Runtime, Tools: []string{}}); e != context.Canceled {
		t.Fatal(e)
	}
}
