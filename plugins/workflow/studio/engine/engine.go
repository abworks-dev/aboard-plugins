// Package eino implements control flow only. Business content stays with the caller.
package eino

import (
	"context"
	"errors"
	"math/big"
	"regexp"
	"strconv"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"github.com/cloudwego/eino/compose"
)

var SourceDigest string

func Plugin() sdk.Engine {
	return sdk.Engine{Manifest: sdk.Manifest{API: sdk.API, Package: sdk.Package{ID: "aboard.engine.eino", Version: "1.0.0", Digest: SourceDigest}, Publisher: "Aboard", Source: "github.com/abworks-dev/aboard-plugins/plugins/workflow/studio", License: "Apache-2.0", Platform: "windows-amd64", Slot: "engine", Provider: "eino.graph.v1", Contract: sdk.EngineContract, Label: "Eino 工作流引擎", Description: "编排通用流程，支持条件分支、等待智能体回复与人工复核。", Requires: []string{}, Fields: []sdk.Field{}, Contributions: []sdk.Contribution{}}, Run: run}
}

var invalid = errors.New("invalid workflow transition")
var comparison = regexp.MustCompile(`^\s*([-+]?[0-9]+(?:\.[0-9]+|/[1-9][0-9]*)?)\s*(==|!=|>=|<=|>|<)\s*([-+]?[0-9]+(?:\.[0-9]+|/[1-9][0-9]*)?)\s*$`)

func decide(expr string) (bool, error) {
	m := comparison.FindStringSubmatch(expr)
	if m == nil || len(expr) > 4096 {
		return false, invalid
	}
	a, ok := new(big.Rat).SetString(m[1])
	if !ok {
		return false, invalid
	}
	b, ok := new(big.Rat).SetString(m[3])
	if !ok {
		return false, invalid
	}
	d := a.Cmp(b)
	return map[string]bool{"==": d == 0, "!=": d != 0, ">": d > 0, "<": d < 0, ">=": d >= 0, "<=": d <= 0}[m[2]], nil
}
func key(i int64) string {
	if i == 0 {
		return compose.END
	}
	return "node-" + strconv.FormatInt(i, 10)
}

type token struct {
	Destination string
	Result      sdk.EngineResult
}

func finish(state string, cursor int64) token {
	return token{compose.END, sdk.EngineResult{State: state, Cursor: cursor}}
}

// Compile only the reachable segment. A wait ends this invocation. A new
// invocation resumes at that node with an explicit Host-confirmed decision.
func run(ctx context.Context, g sdk.EngineGraph, visit sdk.EngineVisit) (sdk.EngineResult, error) {
	var empty sdk.EngineResult
	if !g.Valid() || visit == nil || ctx.Err() != nil {
		return empty, invalid
	}
	graph := compose.NewGraph[token, token]()
	reachable := map[int64]bool{g.Entry: true}
	links := make([]map[string]bool, len(g.Nodes))
	for j, n := range g.Nodes {
		i := int64(j + 1)
		if !reachable[i] {
			continue
		}
		resuming := i == g.Entry && g.Action == "resume"
		wait := n.Kind == "review" || n.Kind == "agent" && !resuming
		ends := map[string]bool{}
		if wait {
			ends[compose.END] = true
		} else {
			ends[key(n.Next)] = true
			reachable[n.Next] = true
			if !resuming {
				ends[key(n.Otherwise)] = true
				reachable[n.Otherwise] = true
			}
		}
		err := graph.AddLambdaNode(key(i), compose.InvokableLambda(func(c context.Context, _ token) (token, error) {
			if err := c.Err(); err != nil {
				return token{}, err
			}
			observed, e := visit(i)
			if e != nil {
				return token{}, e
			}
			if c.Err() != nil {
				return token{}, c.Err()
			}
			if n.Kind != "condition" && observed.Comparison != "" {
				return token{}, invalid
			}
			if wait {
				if n.Kind == "agent" {
					return finish("awaitingAgent", i), nil
				}
				if i == g.Entry && g.Action == "accept" {
					return finish("accepted", 0), nil
				}
				if i == g.Entry && g.Action == "reject" {
					return finish("rejected", 0), nil
				}
				return finish("awaitingReview", i), nil
			}
			success := observed.OK
			if n.Kind == "condition" {
				success, e = decide(observed.Comparison)
				if e != nil {
					return token{}, e
				}
			}
			next := n.Next
			if !success {
				next = n.Otherwise
				if next == 0 && n.Kind != "condition" {
					return finish("failed", 0), nil
				}
			}
			if next == 0 {
				return finish("completed", 0), nil
			}
			return token{Destination: key(next)}, nil
		}))
		if err != nil {
			return empty, err
		}
		links[j] = ends
	}
	// Eino checks destination identity when connecting each branch.
	for j, ends := range links {
		if ends == nil {
			continue
		}
		i := int64(j + 1)
		var err error
		if len(ends) == 1 {
			for dest := range ends {
				err = graph.AddEdge(key(i), dest)
			}
		} else {
			err = graph.AddBranch(key(i), compose.NewGraphBranch(func(_ context.Context, v token) (string, error) { return v.Destination, nil }, ends))
		}
		if err != nil {
			return empty, err
		}
	}
	if err := graph.AddEdge(compose.START, key(g.Entry)); err != nil {
		return empty, err
	}
	compiled, err := graph.Compile(ctx, compose.WithMaxRunSteps(18))
	if err != nil {
		return empty, err
	}
	done, err := compiled.Invoke(ctx, token{})
	if err != nil {
		return empty, err
	}
	if done.Destination != compose.END || done.Result.State == "" {
		return empty, invalid
	}
	return done.Result, nil
}
