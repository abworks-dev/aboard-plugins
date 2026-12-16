// Package support adapts the customer support role to one approved engine.
package support

import (
	"context"
	"errors"
	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"slices"
)

var Version = "1.0.0"
var SourceDigest string

func profile(v string) sdk.AgentProfile {
	p := sdk.AgentProfile{Format: sdk.AgentFormat, Runtime: "pi", Layout: "conversation", Role: "售后答疑员", Instructions: "用简洁的中文回答买家的售后问题。区分已知条件和需要向商家核实的信息，不代替商家承诺退款或保修。", Example: "耳机到货后左耳没有声音，怎么申请售后？", Tools: []string{"read_resource_version"}}
	switch v {
	case "1.0.0":
	case "1.1.0":
		p.Runtime = "eino"
		p.Layout = "review"
		p.Role = "售后复核员"
		p.Instructions = "先核对用户提供的凭据、日期与售后条款，再给出可直接回复买家的建议。标出不确定的信息，不承诺退款或保修。"
		p.Example = "保修期为十二个月，购买九个月后出现故障。还需要向买家确认哪些信息？"
		p.Tools = append(p.Tools, "search_knowledge", "calculate")
	default:
		panic("unsupported agent package version")
	}
	return p
}
func adapt(ctx context.Context, p sdk.AgentProfile, q sdk.AdapterRequest) (sdk.AdapterPlan, error) {
	if err := ctx.Err(); err != nil {
		return sdk.AdapterPlan{}, err
	}
	if !p.Allows(q) {
		return sdk.AdapterPlan{}, errors.New("unsupported request")
	}
	plan := sdk.AdapterPlan{Runtime: p.Runtime, Style: "brief"}
	switch {
	case q.FollowUp:
		plan.Style = "follow-up"
	case slices.Contains(q.Tools, "calculate"):
		plan.Style = "amounts"
	case len(q.Tools) > 0:
		plan.Style = "sources"
	case p.Layout == "review":
		plan.Style = "checklist"
	}
	return plan, nil
}
func Plugin() sdk.AgentAdapter {
	p := profile(Version)
	return sdk.AgentAdapter{Manifest: sdk.Manifest{API: sdk.API, Package: sdk.Package{ID: "aboard.agent.support", Version: Version, Digest: SourceDigest}, Publisher: "Aboard", Source: "aboard-plugins/agents/support", License: "LicenseRef-Aboard-Internal", Platform: "windows-amd64", Slot: "agent", Provider: "support.advisor.v1", Contract: sdk.AgentContract, Label: "售后答疑", Description: "协助核对保修条件、整理回复。不会向买家发送消息或办理退款。", Requires: []string{}, Fields: []sdk.Field{}, Contributions: []sdk.Contribution{}, Extensions: sdk.Extensions{Format: sdk.ExtensionFormat, Page: "答疑备忘", KeyLabel: "主题", ValueLabel: "备注", Scope: "personal", ValueType: "text", Node: "none", Tool: "none"}, Agent: &p}, Adapt: func(ctx context.Context, q sdk.AdapterRequest) (sdk.AdapterPlan, error) { return adapt(ctx, p, q) }}
}
