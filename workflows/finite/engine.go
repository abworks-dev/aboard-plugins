// Package finite walks a validated forward graph using one program counter.
package finite

import (
	"context"
	"errors"
	"math/big"
	"regexp"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
)

// Both values are fixed by the packager in the worker and the pack command.
var SourceDigest string
var Profile = "full"

func Plugin() sdk.Engine {
	m := sdk.Manifest{API: sdk.API, Package: sdk.Package{ID: "aboard.engine.finite", Version: "1.0.0", Digest: SourceDigest}, Publisher: "Aboard", Source: "aboard-plugins/workflows/finite", License: "LicenseRef-Aboard-Internal", Platform: "windows-amd64", Slot: "engine", Provider: "finite.walk.v1", Contract: sdk.EngineContract, Label: "有限图解释器", Description: "沿流程逐步运行，支持条件、智能体等待和人工复核。", Requires: []string{}, Fields: []sdk.Field{}, Contributions: []sdk.Contribution{}}
	switch Profile {
	case "full":
	case "auto":
		m.Package.ID = "aboard.engine.finite.auto"
		m.Provider = "finite.auto.v1"
		m.Contract = "workflow.engine.auto.v1"
		m.Label = "自动流程解释器"
		m.Description = "仅供能力验证。支持自动分支和智能体等待，不能处理人工复核。"
	default:
		return sdk.Engine{}
	}
	return sdk.Engine{Manifest: m, Run: interpreter{review: Profile == "full"}.run}
}

type interpreter struct{ review bool }

var errGraph = errors.New("unsupported control graph or signal")

// Do not let Rat.SetString admit exponents, bases, or an unbounded denominator.
const numeral = `[+-]?[0-9]+(?:\.[0-9]+|/[1-9][0-9]*)?`

var operands = regexp.MustCompile(`^\s*(` + numeral + `)\s*(<=|>=|!=|==|<|>)\s*(` + numeral + `)\s*$`)

func compare(expr string) (bool, error) {
	if len(expr) > 4096 {
		return false, errGraph
	}
	parts := operands.FindStringSubmatch(expr)
	if parts == nil {
		return false, errGraph
	}
	x, ok := new(big.Rat).SetString(parts[1])
	if !ok {
		return false, errGraph
	}
	y, ok := new(big.Rat).SetString(parts[3])
	if !ok {
		return false, errGraph
	}
	switch d := x.Cmp(y); parts[2] {
	case "<":
		return d < 0, nil
	case "<=":
		return d <= 0, nil
	case "==":
		return d == 0, nil
	case ">=":
		return d >= 0, nil
	case ">":
		return d > 0, nil
	default:
		return d != 0, nil
	}
}

func (machine interpreter) run(ctx context.Context, g sdk.EngineGraph, visit sdk.EngineVisit) (sdk.EngineResult, error) {
	var empty sdk.EngineResult
	if visit == nil || !g.Valid() {
		return empty, errGraph
	}
	if !machine.review {
		for _, node := range g.Nodes {
			if node.Kind == "review" {
				return empty, errGraph
			}
		}
	}
	// A checkpoint is acknowledged once at its original cursor. Earlier effects
	// are never requested. Only the caller can supply the actual saved decision.
	pc := g.Entry
	for pc != 0 {
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		node := g.Nodes[pc-1]
		signal, err := visit(pc)
		if err != nil {
			return empty, err
		}
		if err = ctx.Err(); err != nil {
			return empty, err
		}
		if (node.Kind == "condition") != (signal.Comparison != "") {
			return empty, errGraph
		}
		ok := signal.OK
		switch node.Kind {
		case "condition":
			if signal.OK {
				return empty, errGraph
			}
			ok, err = compare(signal.Comparison)
			if err != nil {
				return empty, err
			}
		case "agent":
			if !ok {
				return empty, errGraph
			}
			if pc != g.Entry || g.Action != "resume" {
				return sdk.EngineResult{State: "awaitingAgent", Cursor: pc}, nil
			}
		case "review":
			if !ok {
				return empty, errGraph
			}
			if pc == g.Entry {
				switch g.Action {
				case "accept":
					return sdk.EngineResult{State: "accepted"}, nil
				case "reject":
					return sdk.EngineResult{State: "rejected"}, nil
				}
			}
			return sdk.EngineResult{State: "awaitingReview", Cursor: pc}, nil
		}
		if ok {
			pc = node.Next
		} else {
			pc = node.Otherwise
			if pc == 0 && node.Kind != "condition" {
				return sdk.EngineResult{State: "failed"}, nil
			}
		}
	}
	return sdk.EngineResult{State: "completed"}, nil
}
