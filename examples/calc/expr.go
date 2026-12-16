package calc

import (
	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

// The grammar is deliberately closed. Decimal literals are read directly into
// rationals. There is no host-language evaluation or name lookup.
var token = regexp.MustCompile(`(?i)^(0x[0-9a-f](_?[0-9a-f])*|0b[01](_?[01])*|0o[0-7](_?[0-7])*|([0-9](_?[0-9])*(\.[0-9](_?[0-9])*)?|\.[0-9](_?[0-9])*)(e[+-]?[0-9]+)?|[a-z]+|\*\*|[-+*/%^(),])`)
var precedence = map[string]int{"+": 1, "-": 1, "*": 2, "/": 2, "%": 2, "^": 3, "**": 3}

type parser struct{ src, err string }

func (p *parser) fail(code string) *big.Rat {
	if p.err == "" {
		p.err = code
	}
	return new(big.Rat)
}
func (p *parser) peek() string {
	if p.err != "" {
		return ""
	}
	p.src = strings.TrimLeft(p.src, " ")
	s := token.FindString(p.src)
	if s == "" && p.src != "" {
		p.fail("syntax")
	}
	return s
}
func (p *parser) take() string { s := p.peek(); p.src = p.src[len(s):]; return strings.ToLower(s) }
func (p *parser) bound(q *big.Rat) *big.Rat {
	if q.Num().BitLen() > sdk.MaxBits || q.Denom().BitLen() > sdk.MaxBits {
		return p.fail("limit")
	}
	return q
}
func (p *parser) expr(min, depth int) *big.Rat {
	if depth > 48 {
		return p.fail("limit")
	}
	s := p.take()
	var a *big.Rat
	switch {
	case s == "":
		return p.fail("syntax")
	case s == "(":
		a = p.expr(0, depth+1)
		if p.take() != ")" {
			return p.fail("syntax")
		}
	case s == "-" || s == "+":
		a = p.expr(3, depth+1)
		if s == "-" {
			a.Neg(a)
		}
	case s[0] >= 'a' && s[0] <= 'z':
		if p.take() != "(" {
			return p.fail("syntax")
		}
		if s == "convert" {
			a = p.convert(depth)
			break
		}
		args := []*big.Rat{p.expr(0, depth+1)}
		for p.peek() == "," {
			p.take()
			args = append(args, p.expr(0, depth+1))
		}
		if p.take() != ")" {
			return p.fail("syntax")
		}
		a = p.function(s, args)
	default:
		s = strings.ReplaceAll(s, "_", "")
		if i := strings.IndexByte(s, 'e'); i >= 0 && !strings.HasPrefix(s, "0x") {
			e, err := strconv.Atoi(s[i+1:])
			if err != nil || e > 1200 || e < -1200 {
				return p.fail("limit")
			}
		}
		var ok bool
		a, ok = new(big.Rat).SetString(s)
		if !ok {
			return p.fail("syntax")
		}
	}
	a = p.bound(a)
	for p.err == "" {
		op := p.peek()
		prec := precedence[op]
		if prec == 0 || prec < min {
			break
		}
		p.take()
		next := prec + 1
		if prec == 3 {
			next = prec
		}
		b := p.expr(next, depth+1)
		if p.err != "" {
			break
		}
		switch op {
		case "+":
			a.Add(a, b)
		case "-":
			a.Sub(a, b)
		case "*":
			a.Mul(a, b)
		case "/", "%":
			if b.Sign() == 0 {
				return p.fail("divisionByZero")
			}
			q := new(big.Rat).Quo(a, b)
			if op == "/" {
				a = q
			} else {
				n := new(big.Int).Quo(q.Num(), q.Denom())
				a.Sub(a, b.Mul(b, q.SetInt(n)))
			}
		case "^", "**":
			if !b.IsInt() {
				return p.fail("domain")
			}
			exp := new(big.Int).Abs(b.Num())
			if !exp.IsInt64() || exp.Int64() > 4096 {
				return p.fail("limit")
			}
			if b.Sign() < 0 {
				if a.Sign() == 0 {
					return p.fail("divisionByZero")
				}
				a.Inv(a)
			}
			if int64(max(a.Num().BitLen(), a.Denom().BitLen())-1)*exp.Int64() >= sdk.MaxBits {
				return p.fail("limit")
			}
			a.SetFrac(new(big.Int).Exp(a.Num(), exp, nil), new(big.Int).Exp(a.Denom(), exp, nil))
		}
		a = p.bound(a)
	}
	return a
}
func (p *parser) function(name string, xs []*big.Rat) *big.Rat {
	a := xs[0]
	switch name {
	case "days", "adddays", "addmonths", "addyears", "weekday", "isoweek", "yearday", "unix":
		return p.calendar(name, xs)
	case "min", "max":
		for _, x := range xs[1:] {
			if name == "min" && x.Cmp(a) < 0 || name == "max" && x.Cmp(a) > 0 {
				a = x
			}
		}
		return a
	case "gcd", "lcm":
		v := new(big.Int)
		if name == "lcm" {
			v.SetInt64(1)
		}
		for _, x := range xs {
			if !x.IsInt() {
				return p.fail("domain")
			}
			g := new(big.Int).GCD(nil, nil, v, x.Num())
			if name == "gcd" {
				v = g
			} else if g.Sign() != 0 {
				v.Quo(v, g)
				v.Mul(v, x.Num())
				v.Abs(v)
			}
			if v.BitLen() > sdk.MaxBits {
				return p.fail("limit")
			}
		}
		return a.SetInt(v)
	}
	if len(xs) != 1 {
		return p.fail("syntax")
	}
	switch name {
	case "abs":
		return a.Abs(a)
	case "fact":
		if !a.IsInt() || a.Sign() < 0 {
			return p.fail("domain")
		}
		if !a.Num().IsInt64() || a.Num().Int64() > 500 {
			return p.fail("limit")
		}
		return a.SetInt(new(big.Int).MulRange(1, a.Num().Int64()))
	case "round":
		q, _ := new(big.Rat).SetString(a.FloatString(0))
		return q
	case "floor", "ceil", "trunc":
		q := new(big.Int).Quo(a.Num(), a.Denom())
		if !a.IsInt() && (name == "ceil" && a.Sign() > 0 || name == "floor" && a.Sign() < 0) {
			q.Add(q, big.NewInt(int64(a.Sign())))
		}
		return a.SetInt(q)
	}
	return p.fail("syntax")
}
