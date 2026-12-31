package main

import (
	"fmt"
	"math/big"
	"regexp"
	"strings"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const (
	targetKindInteger = "integer"
	targetKindMoney   = "money"
	targetKindDecimal = "decimal"

	opSum   = "sum"
	opAvg   = "avg"
	opCount = "count"
	opMin   = "min"
	opMax   = "max"

	maxDecimalScale = 6
)

var (
	// strictDecimalPattern accepts canonical base-10 integer or decimal strings
	// without leading zeros (except single "0"), without "+" sign, without
	// scientific notation, and without surrounding whitespace.
	strictDecimalPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,17})(\.[0-9]{1,12})?$`)

	bigZero             = big.NewInt(0)
	bigOne              = big.NewInt(1)
	bigTen              = big.NewInt(10)
	bigHundred          = big.NewInt(100)
	maxIntegerBound     = big.NewInt(999_999_999)
	maxMoneyCentsBound  = big.NewInt(999_999_999_999)
	maxDecimalScaled6   = big.NewInt(999_999_999_999_999_999) // 999999999999.999999 * 10^6
	pow10Table          = [maxDecimalScale + 1]*big.Int{
		big.NewInt(1),
		big.NewInt(10),
		big.NewInt(100),
		big.NewInt(1_000),
		big.NewInt(10_000),
		big.NewInt(100_000),
		big.NewInt(1_000_000),
	}
)

// parseDecimalExact parses a strict base-10 numeric literal into an exact *big.Rat.
// It rejects empty strings, whitespace, NaN, Inf, scientific notation, fractions,
// leading "+", negative zero ("-0", "-0.00"), and any non-numeric input.
func parseDecimalExact(raw string) (*big.Rat, error) {
	if !strictDecimalPattern.MatchString(raw) {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid base-10 numeric value")
	}
	neg := strings.HasPrefix(raw, "-")
	body := raw
	if neg {
		body = raw[1:]
		hasNonZero := false
		for i := 0; i < len(body); i++ {
			if body[i] >= '1' && body[i] <= '9' {
				hasNonZero = true
				break
			}
		}
		if !hasNonZero {
			return nil, sdk.NewToolError(sdk.CodeInvalidInput, "negative zero is not allowed")
		}
	}

	wholeStr, fracStr, hasFrac := strings.Cut(body, ".")
	digits := wholeStr
	den := new(big.Int).Set(bigOne)
	if hasFrac {
		digits = wholeStr + fracStr
		den = new(big.Int).Exp(bigTen, big.NewInt(int64(len(fracStr))), nil)
	}
	num, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid base-10 numeric value")
	}
	if neg {
		num.Neg(num)
	}
	return new(big.Rat).SetFrac(num, den), nil
}

// roundHalfAwayFromZero computes round(r * 10^scale) using exact integer
// arithmetic and half-away-from-zero tie breaking. Zero is always returned
// with non-negative sign.
func roundHalfAwayFromZero(r *big.Rat, scale int) *big.Int {
	if r == nil || r.Sign() == 0 {
		return new(big.Int)
	}
	neg := r.Sign() < 0
	absNum := new(big.Int).Abs(r.Num())
	den := r.Denom()

	scaledNum := new(big.Int).Mul(absNum, pow10Table[scale])
	quot, rem := new(big.Int).QuoRem(scaledNum, den, new(big.Int))

	// Half-away-from-zero: round up magnitude iff rem/den >= 1/2 (i.e. 2*rem >= den).
	twiceRem := new(big.Int).Lsh(rem, 1)
	if twiceRem.Cmp(den) >= 0 {
		quot.Add(quot, bigOne)
	}
	if neg && quot.Sign() > 0 {
		quot.Neg(quot)
	}
	return quot
}

// formatTargetValue rounds r with half-away-from-zero to targetKind/scale and
// validates Host-compatible formatting and bounds.
func formatTargetValue(r *big.Rat, targetKind string, scale int) (string, error) {
	switch targetKind {
	case targetKindInteger:
		if scale != 0 {
			return "", sdk.NewToolError(sdk.CodeInvalidInput, "integer targetKind requires scale 0")
		}
		rounded := roundHalfAwayFromZero(r, 0)
		if rounded.Sign() < 0 {
			return "", sdk.NewToolError(sdk.CodeInvalidInput, "integer rollup result must be >= 0")
		}
		if rounded.Cmp(maxIntegerBound) > 0 {
			return "", sdk.NewToolError(sdk.CodeInvalidInput, "integer rollup result exceeds maximum 999999999")
		}
		return rounded.String(), nil

	case targetKindMoney:
		if scale != 2 {
			return "", sdk.NewToolError(sdk.CodeInvalidInput, "money targetKind requires scale 2")
		}
		cents := roundHalfAwayFromZero(r, 2)
		if cents.Sign() < 0 {
			return "", sdk.NewToolError(sdk.CodeInvalidInput, "money rollup result must be >= 0.00")
		}
		if cents.Cmp(maxMoneyCentsBound) > 0 {
			return "", sdk.NewToolError(sdk.CodeInvalidInput, "money rollup result exceeds maximum 9999999999.99")
		}
		whole, frac := new(big.Int).QuoRem(cents, bigHundred, new(big.Int))
		return fmt.Sprintf("%s.%02d", whole.String(), frac.Int64()), nil

	case targetKindDecimal:
		if scale < 0 || scale > maxDecimalScale {
			return "", sdk.NewToolError(sdk.CodeInvalidInput, "decimal scale must be between 0 and 6")
		}
		scaled := roundHalfAwayFromZero(r, scale)
		if scaled.Sign() == 0 {
			return "0", nil
		}
		absScaled := new(big.Int).Abs(scaled)
		scaledAt6 := new(big.Int).Mul(absScaled, pow10Table[maxDecimalScale-scale])
		if scaledAt6.Cmp(maxDecimalScaled6) > 0 {
			return "", sdk.NewToolError(sdk.CodeInvalidInput, "decimal rollup result exceeds +-999999999999.999999")
		}
		neg := scaled.Sign() < 0
		if scale == 0 {
			if neg {
				return "-" + absScaled.String(), nil
			}
			return absScaled.String(), nil
		}
		whole, frac := new(big.Int).QuoRem(absScaled, pow10Table[scale], new(big.Int))
		fracStr := frac.String()
		if len(fracStr) < scale {
			fracStr = strings.Repeat("0", scale-len(fracStr)) + fracStr
		}
		fracStr = strings.TrimRight(fracStr, "0")
		var out string
		if fracStr == "" {
			out = whole.String()
		} else {
			out = whole.String() + "." + fracStr
		}
		if neg {
			return "-" + out, nil
		}
		return out, nil

	default:
		return "", sdk.NewToolError(sdk.CodeInvalidInput, "unsupported targetKind")
	}
}

// resolveEmptyValue validates an optional emptyValue override or computes the
// default empty-set output string for targetKind/scale.
func resolveEmptyValue(raw *string, targetKind string, scale int) (string, bool, error) {
	if raw == nil {
		switch targetKind {
		case targetKindMoney:
			return "0.00", false, nil
		case targetKindInteger, targetKindDecimal:
			return "0", false, nil
		default:
			return "", false, sdk.NewToolError(sdk.CodeInvalidInput, "unsupported targetKind")
		}
	}
	if *raw == "" {
		return "", true, nil
	}
	r, err := parseDecimalExact(*raw)
	if err != nil {
		return "", false, sdk.NewToolError(sdk.CodeInvalidInput, "invalid emptyValue literal")
	}
	scaledCheck := new(big.Rat).Mul(r, new(big.Rat).SetInt(pow10Table[scale]))
	if !scaledCheck.IsInt() {
		return "", false, sdk.NewToolError(sdk.CodeInvalidInput, "emptyValue precision exceeds targetKind scale")
	}
	formatted, err := formatTargetValue(r, targetKind, scale)
	if err != nil {
		return "", false, err
	}
	return formatted, true, nil
}

// aggregateChildren filters child records and computes the exact rollup value
// string along with the number of contributing matched rows.
func aggregateChildren(rows []sdk.DeclarativeRecord, cfg rollupConfig) (string, int, error) {
	if cfg.Op == opCount {
		matched := 0
		for _, row := range rows {
			if !matchesFilter(row.Cells, cfg.FilterField, cfg.FilterValue) {
				continue
			}
			if cfg.SourceField == "" {
				matched++
				continue
			}
			if strings.TrimSpace(cellValue(row.Cells, cfg.SourceField)) != "" {
				matched++
			}
		}
		if matched == 0 && cfg.HasExplicitEmpty {
			return cfg.EmptyValue, 0, nil
		}
		formatted, err := formatTargetValue(new(big.Rat).SetInt64(int64(matched)), cfg.TargetKind, cfg.Scale)
		if err != nil {
			return "", 0, err
		}
		return formatted, matched, nil
	}

	var (
		matched int
		accSum  = new(big.Rat)
		accMin  *big.Rat
		accMax  *big.Rat
	)

	for _, row := range rows {
		if !matchesFilter(row.Cells, cfg.FilterField, cfg.FilterValue) {
			continue
		}
		srcRaw := cellValue(row.Cells, cfg.SourceField)
		if srcRaw == "" {
			continue
		}
		var rowVal *big.Rat
		if cfg.MultiplyField != "" {
			mulRaw := cellValue(row.Cells, cfg.MultiplyField)
			if mulRaw == "" {
				continue
			}
			srcVal, err := parseDecimalExact(srcRaw)
			if err != nil {
				return "", 0, sdk.NewToolError(sdk.CodeInvalidInput, fmt.Sprintf("invalid numeric cell in child field %q", cfg.SourceField))
			}
			mulVal, err := parseDecimalExact(mulRaw)
			if err != nil {
				return "", 0, sdk.NewToolError(sdk.CodeInvalidInput, fmt.Sprintf("invalid numeric cell in child field %q", cfg.MultiplyField))
			}
			rowVal = new(big.Rat).Mul(srcVal, mulVal)
		} else {
			var err error
			rowVal, err = parseDecimalExact(srcRaw)
			if err != nil {
				return "", 0, sdk.NewToolError(sdk.CodeInvalidInput, fmt.Sprintf("invalid numeric cell in child field %q", cfg.SourceField))
			}
		}

		matched++
		switch cfg.Op {
		case opSum, opAvg:
			accSum.Add(accSum, rowVal)
		case opMin:
			if accMin == nil || rowVal.Cmp(accMin) < 0 {
				accMin = new(big.Rat).Set(rowVal)
			}
		case opMax:
			if accMax == nil || rowVal.Cmp(accMax) > 0 {
				accMax = new(big.Rat).Set(rowVal)
			}
		}
	}

	if matched == 0 {
		return cfg.EmptyValue, 0, nil
	}

	var result *big.Rat
	switch cfg.Op {
	case opSum:
		result = accSum
	case opAvg:
		result = new(big.Rat).Quo(accSum, new(big.Rat).SetInt64(int64(matched)))
	case opMin:
		result = accMin
	case opMax:
		result = accMax
	default:
		return "", 0, sdk.NewToolError(sdk.CodeInvalidInput, "unsupported rollup operation")
	}

	formatted, err := formatTargetValue(result, cfg.TargetKind, cfg.Scale)
	if err != nil {
		return "", 0, err
	}
	return formatted, matched, nil
}

func matchesFilter(cells map[string]string, filterField, filterValue string) bool {
	if filterField == "" {
		return true
	}
	return cellValue(cells, filterField) == filterValue
}

func cellValue(cells map[string]string, field string) string {
	if cells == nil {
		return ""
	}
	return cells[field]
}
