// Package calc adapts the exact arithmetic of @magpie-community/tools-calc 0.1.0.
// See LICENSE and https://github.com/magpie-community/plugins/tree/58b4d282eb3d681f951e5403a873acf29e4ff30f/packages/calc
package calc

import (
	"context"
	_ "embed"
	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
)

//go:embed LICENSE
var notice string

// Populated by the pinned build from the project inputs.
var SourceDigest string
var Version = "1.0.0"

const PackageID = "aboard.examples.calc"

func Plugin() sdk.Calculator {
	if notice == "" {
		panic("missing license")
	}
	return sdk.Calculator{Manifest: sdk.Manifest{API: sdk.API, Package: sdk.Package{ID: PackageID, Version: Version, Digest: SourceDigest}, Publisher: "Aboard", Source: "magpie-community/plugins@58b4d282eb3d681f951e5403a873acf29e4ff30f/packages/calc · Go 移植", License: "MIT", Platform: "windows-amd64", Provider: PackageID + ".exact", Label: "精确算术", Description: "精确计算、单位换算和公历日期加减，保留分数与舍入说明。", Slot: "compute", Contract: sdk.ComputeContract, Requires: []string{}, Fields: []sdk.Field{}, Contributions: []sdk.Contribution{}}, Calculate: calculate}
}
func calculate(ctx context.Context, in sdk.Expression) (sdk.Answer, error) {
	p := parser{src: in.Expression}
	value := p.expr(0, 0)
	if p.err != "" {
		return sdk.Answer{Code: p.err}, nil
	}
	if p.peek() != "" || p.err != "" {
		return sdk.Answer{Code: "syntax"}, nil
	}
	return sdk.Format(value, in.Places), ctx.Err()
}
