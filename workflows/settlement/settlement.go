// Package settlement provides a standalone order settlement workflow.
package settlement

import (
	"context"
	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"math/big"
	"strings"
)

var Version = "1.0.0"
var SourceDigest string

func Template(version string) sdk.Workflow {
	w := sdk.Workflow{Format: sdk.WorkflowFormat, Layout: "columns", Nodes: []sdk.WorkflowNode{
		{Kind: "units", Initial: 3, Places: 2}, {Kind: "deduct", Initial: 200, Places: 2},
	}}
	switch version {
	case "1.0.0":
	case "1.1.0":
		w.Layout = "vertical"
		w.Nodes = append(w.Nodes, sdk.WorkflowNode{Kind: "fee", Initial: 500, Places: 2})
	default:
		panic("unsupported workflow version")
	}
	w.Nodes = append(w.Nodes, sdk.WorkflowNode{Kind: "split", Initial: 2, Places: 2})
	return w
}

func Plugin() sdk.Calculator {
	items, err := Template(Version).Contributions()
	if err != nil {
		panic(err)
	}
	return sdk.Calculator{Manifest: sdk.Manifest{
		API: sdk.API, Package: sdk.Package{ID: "aboard.workflow.settlement", Version: Version, Digest: SourceDigest},
		Publisher: "Aboard", Source: "aboard-plugins/workflows/settlement", License: "LicenseRef-Aboard-Internal", Platform: "windows-amd64",
		Slot: "compute", Contract: sdk.ComputeContract, Provider: "settlement.exact.v1", Label: "订单结算", Description: "输入单价，核对整单金额和每份应付。只计算，不下单或扣款。",
		Requires: []string{}, Fields: []sdk.Field{}, Contributions: items,
		Extensions: sdk.Extensions{Format: sdk.ExtensionFormat, Page: "金额备忘", KeyLabel: "用途", ValueLabel: "金额", ValueType: "decimal", Scope: "personal", Node: "calculate", Tool: "none"},
	}, Calculate: calculate}
}

// Only signed decimal literals, parentheses and the four arithmetic operators.
// Keep fractions exact across node boundaries and round only for presentation.
type parser struct {
	rest string
	code string
}

func (p *parser) peek() byte {
	p.rest = strings.TrimLeft(p.rest, " ")
	if p.rest == "" || p.code != "" {
		return 0
	}
	return p.rest[0]
}
func (p *parser) fail(code string) *big.Rat {
	if p.code == "" {
		p.code = code
	}
	return new(big.Rat)
}
func (p *parser) atom(depth int) *big.Rat {
	if depth > 48 {
		return p.fail("limit")
	}
	switch p.peek() {
	case '(', '+', '-':
		op := p.rest[0]
		p.rest = p.rest[1:]
		if op == '(' {
			v := p.parse(1, depth+1)
			if p.peek() != ')' {
				return p.fail("syntax")
			}
			p.rest = p.rest[1:]
			return v
		}
		v := p.atom(depth + 1)
		if op == '-' {
			v.Neg(v)
		}
		return v
	}
	n := 0
	dot := false
	for n < len(p.rest) {
		c := p.rest[n]
		if c == '.' && !dot {
			dot = true
		} else if c < '0' || c > '9' {
			break
		}
		n++
	}
	if n == 0 {
		return p.fail("syntax")
	}
	// SetString treats integers with leading zeroes as octal. Use decimal explicitly.
	literal := p.rest[:n]
	p.rest = p.rest[n:]
	if !dot {
		literal += ".0"
	}
	v, ok := new(big.Rat).SetString(literal)
	if !ok {
		return p.fail("syntax")
	}
	return v
}
func (p *parser) parse(min, depth int) *big.Rat {
	left := p.atom(depth)
	for p.code == "" {
		op := p.peek()
		rank := 0
		switch op {
		case '+', '-':
			rank = 1
		case '*', '/':
			rank = 2
		}
		if rank < min {
			break
		}
		p.rest = p.rest[1:]
		right := p.parse(rank+1, depth+1)
		if p.code != "" {
			break
		}
		switch op {
		case '+':
			left.Add(left, right)
		case '-':
			left.Sub(left, right)
		case '*':
			left.Mul(left, right)
		case '/':
			if right.Sign() == 0 {
				return p.fail("divisionByZero")
			}
			left.Quo(left, right)
		}
		if left.Num().BitLen() > sdk.MaxBits || left.Denom().BitLen() > sdk.MaxBits {
			return p.fail("limit")
		}
	}
	return left
}
func calculate(ctx context.Context, in sdk.Expression) (sdk.Answer, error) {
	if !in.Valid() {
		return sdk.Answer{}, sdk.ErrCompute
	}
	p := parser{rest: in.Expression}
	v := p.parse(1, 0)
	if p.peek() != 0 {
		p.fail("syntax")
	}
	if p.code != "" {
		return sdk.Answer{Code: p.code}, ctx.Err()
	}
	return sdk.Format(v, in.Places), ctx.Err()
}
