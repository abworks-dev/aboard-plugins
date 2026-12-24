package main

import (
	"math/big"
	"time"
)

// Multipliers are rational strings, one base per dimension. Unit names preserve case.
var dimensions = []map[string]string{
	{"bit": "1/8", "B": "1", "kB": "1000", "MB": "1000000", "GB": "1000000000", "TB": "1000000000000", "KiB": "1024", "MiB": "1048576", "GiB": "1073741824", "TiB": "1099511627776", "kb": "125", "Mb": "125000", "Gb": "125000000"},
	{"ns": "1/1000000000", "us": "1/1000000", "ms": "1/1000", "s": "1", "min": "60", "h": "3600", "d": "86400", "wk": "604800"},
	{"nm": "1/1000000000", "um": "1/1000000", "mm": "1/1000", "cm": "1/100", "m": "1", "km": "1000", "in": "0.0254", "ft": "0.3048", "yd": "0.9144", "mi": "1609.344", "nmi": "1852", "px": "127/480000", "pt": "127/360000", "pc": "127/30000"},
	{"mg": "0.001", "g": "1", "kg": "1000", "t": "1000000", "oz": "28.349523125", "lb": "453.59237"},
	{"deg": "1", "turn": "360", "grad": "0.9"},
	{"C": "1", "K": "1", "F": "5/9"},
}

// Convert absolute temperatures through zero Kelvin, including the affine offset.
func offset(u string) *big.Rat {
	switch u {
	case "C":
		return big.NewRat(27315, 100)
	case "F":
		return big.NewRat(45967, 100)
	}
	return new(big.Rat)
}

func (p *parser) convert(depth int) *big.Rat {
	x := p.expr(0, depth+1)
	if p.take() != "," {
		return p.fail("syntax")
	}
	from := p.peek()
	p.take()
	if p.take() != "," {
		return p.fail("syntax")
	}
	to := p.peek()
	p.take()
	if p.take() != ")" {
		return p.fail("syntax")
	}
	for _, units := range dimensions {
		a, ok := new(big.Rat).SetString(units[from])
		if !ok {
			continue
		}
		b, ok := new(big.Rat).SetString(units[to])
		if !ok {
			return p.fail("domain")
		}
		x.Add(x, offset(from))
		x.Mul(x, a)
		x.Quo(x, b)
		return x.Sub(x, offset(to))
	}
	return p.fail("domain")
}

func civil(n int) (time.Time, bool) {
	y, m, d := n/10000, time.Month(n/100%100), n%100
	dt := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return dt, y >= 1 && y <= 9999 && dt.Year() == y && dt.Month() == m && dt.Day() == d
}

func (p *parser) calendar(name string, args []*big.Rat) *big.Rat {
	count := 2
	switch name {
	case "weekday", "isoweek", "yearday", "unix":
		count = 1
	}
	if len(args) != count {
		return p.fail("syntax")
	}
	var n [2]int
	for i, a := range args {
		if !a.IsInt() || !a.Num().IsInt64() || a.Num().BitLen() > 27 {
			return p.fail("domain")
		}
		n[i] = int(a.Num().Int64())
	}
	t, ok := civil(n[0])
	if !ok {
		return p.fail("domain")
	}
	switch name {
	case "days":
		end, ok := civil(n[1])
		if !ok {
			return p.fail("domain")
		}
		return big.NewRat(end.Unix()-t.Unix(), 86400)
	case "weekday":
		return big.NewRat(int64((t.Weekday()+6)%7+1), 1)
	case "isoweek":
		_, w := t.ISOWeek()
		return big.NewRat(int64(w), 1)
	case "yearday":
		return big.NewRat(int64(t.YearDay()), 1)
	case "unix":
		return big.NewRat(t.Unix(), 1)
	case "adddays":
		t = t.AddDate(0, 0, n[1])
	case "addmonths", "addyears":
		months := n[1]
		if name == "addyears" {
			months *= 12
		}
		if months < -120000 || months > 120000 {
			return p.fail("domain")
		}
		first := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, months, 0)
		day := min(t.Day(), first.AddDate(0, 1, -1).Day())
		t = first.AddDate(0, 0, day-1)
	}
	if t.Year() < 1 || t.Year() > 9999 {
		return p.fail("domain")
	}
	return big.NewRat(int64(t.Year()*10000+int(t.Month())*100+t.Day()), 1)
}
