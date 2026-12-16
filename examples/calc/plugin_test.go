package calc

import (
	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"github.com/abworks-dev/aboard-host/pluginsdk/testkit"
	"math/big"
	"strings"
	"testing"
)

func TestArithmetic(t *testing.T) {
	var cases []testkit.ComputeCase
	for expr, want := range map[string]string{"0.1 + 0.2": "3/10", "2^64": "18446744073709551616", "1/3": "1/3", "2/3": "2/3", "-2^2": "-4", "2^3^2": "512", "2 ** -2": "1/4", "(17.5 * 3 - 2) / 7": "101/14", "-7 % 3": "-1", "0xff + 0b11 + 0o10 + 1_000": "1266", "6.02e23 / 1e-3": "602000000000000000000000000", "gcd(1071, 462) + lcm(4, 6) + max(1, 7/2) + round(-2.5) + floor(-0.5)": "65/2", "fact(20)": "2432902008176640000", "min(4,abs(-3),ceil(1.5))+trunc(-1.2)": "1", "0.3%0.2": "1/10", "010+08": "18"} {
		q, _ := new(big.Rat).SetString(want)
		cases = append(cases, testkit.ComputeCase{Input: sdk.Expression{Expression: expr, Places: 5}, Expected: sdk.Format(q, 5)})
	}
	for expr, code := range map[string]string{"1/0": "divisionByZero", "2^(1/2)": "domain", "(1 + 2": "syntax", "sqrt(2)": "syntax", "1 +": "syntax", "2^1000000": "limit", "1e900000000": "limit", "2^4096": "limit", "0^-1": "divisionByZero", "fact(501)": "limit", "gcd(3,1/2)": "domain", "1 2": "syntax", strings.Repeat("-", 60) + "1": "limit"} {
		cases = append(cases, testkit.ComputeCase{Input: sdk.Expression{Expression: expr, Places: 5}, Expected: sdk.Answer{Code: code}})
	}
	for i, c := range cases {
		if e := testkit.CheckCompute(t.Context(), Plugin(), []testkit.ComputeCase{c}); e != nil {
			t.Fatalf("vector %d: %v", i, e)
		}
	}
	for _, v := range []struct {
		x    string
		n    int64
		want string
	}{{"2/3", 3, "0.667"}, {"-1/100", 1, "0"}, {"-2.5", 0, "-3"}, {"1/3", 5, "0.33333"}} {
		out, e := Plugin().Invoke(t.Context(), sdk.Expression{Expression: v.x, Places: v.n})
		if e != nil || out.Decimal != v.want || !out.Rounded {
			t.Fatal("rounding")
		}
	}
}
