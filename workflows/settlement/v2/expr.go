package main

import (
	"math/big"
	"strings"
)

// Settlement uses signed decimal literals, parentheses and four arithmetic operators.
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
	// Keep leading zeroes decimal when parsing integer literals.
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
		if left.Num().BitLen() > maxBits || left.Denom().BitLen() > maxBits {
			return p.fail("limit")
		}
	}
	return left
}
