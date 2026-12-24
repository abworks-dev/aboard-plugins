// The support worker selects the approved local rendering style for one request.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"slices"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const actionID = "agent.role.plan"

// The build places the selected profile's declarations next to this source.
//
//go:embed manifest.json
var manifestJSON []byte

//go:embed role-contribution.json
var profileJSON []byte

type profile struct {
	ID             string   `json:"id"`
	PackageID      string   `json:"packageId"`
	PackageVersion string   `json:"packageVersion"`
	ActionID       string   `json:"actionId"`
	Label          string   `json:"label"`
	Runtime        string   `json:"runtime"`
	Layout         string   `json:"layout"`
	AllowedTools   []string `json:"allowedTools"`
}

var manifest, role = loadDeclarations()
var handlers = map[string]sdk.Handler{actionID: plan}

func loadDeclarations() (sdk.Manifest, profile) {
	var m sdk.Manifest
	var p profile
	if sdk.DecodeStrict(manifestJSON, &m) != nil || m.Validate() != nil || len(m.Actions) != 1 ||
		sdk.DecodeStrict(profileJSON, &p) != nil || !p.matches(m) {
		panic("invalid support declarations")
	}
	return m, p
}

func (p profile) matches(m sdk.Manifest) bool {
	if m.Actions[0].ID != actionID || m.Actions[0].Scope != sdk.ScopeWorkspace ||
		p.PackageID != m.ID || p.PackageVersion != m.Version || p.ActionID != actionID {
		return false
	}
	switch p.Runtime {
	case "pi":
		return p.ID == "support-advisor" && p.Label == "售后答疑员" && p.Layout == "conversation" &&
			slices.Equal(p.AllowedTools, []string{"read_resource_version"})
	case "eino":
		return p.ID == "support-reviewer" && p.Label == "售后复核员" && p.Layout == "review" &&
			slices.Equal(p.AllowedTools, []string{"read_resource_version", "search_knowledge", "calculate"})
	default:
		return false
	}
}

type request struct {
	Runtime             string `json:"runtime"`
	FollowUp            bool   `json:"followUp"`
	ReadResourceVersion bool   `json:"readResourceVersion"`
	SearchKnowledge     bool   `json:"searchKnowledge"`
	Calculate           bool   `json:"calculate"`
}

func plan(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := manifest.Actions[0].Input.Check(input); err != nil {
		return nil, err
	}
	var q request
	if err := sdk.DecodeStrict(input, &q); err != nil {
		return nil, err
	}
	usesTools := q.ReadResourceVersion || q.SearchKnowledge || q.Calculate
	if q.Runtime != role.Runtime || q.FollowUp && usesTools ||
		q.SearchKnowledge && !slices.Contains(role.AllowedTools, "search_knowledge") ||
		q.Calculate && !slices.Contains(role.AllowedTools, "calculate") {
		return nil, sdk.ErrRejected
	}
	style := "brief"
	switch {
	case q.FollowUp:
		style = "follow-up"
	case q.Calculate:
		style = "amounts"
	case usesTools:
		style = "sources"
	case role.Layout == "review":
		style = "checklist"
	}
	return json.Marshal(map[string]string{"style": style})
}

func main() {
	if err := sdk.Serve(context.Background(), os.Stdin, os.Stdout, handlers); err != nil {
		fmt.Fprintln(os.Stderr, "support role worker failed")
		os.Exit(1)
	}
}
