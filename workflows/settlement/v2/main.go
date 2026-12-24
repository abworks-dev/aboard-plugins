// The order settlement worker evaluates the arithmetic used by settlement nodes.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"regexp"
	"strings"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const maxBits = 4096

var expressionText = regexp.MustCompile(`^[a-zA-Z0-9_.,+*/%() ^-]{1,512}$`)

//go:embed manifest.json
var manifestJSON []byte

var manifest = loadManifest()
var handlers = map[string]sdk.Handler{manifest.Actions[0].ID: calculate}

func loadManifest() sdk.Manifest {
	var m sdk.Manifest
	if sdk.DecodeStrict(manifestJSON, &m) != nil || m.Validate() != nil || len(m.Actions) != 1 {
		panic("invalid settlement metadata")
	}
	return m
}

func main() {
	if err := sdk.Serve(context.Background(), os.Stdin, os.Stdout, handlers); err != nil {
		fmt.Fprintln(os.Stderr, "settlement worker failed")
		os.Exit(1)
	}
}

type answer struct {
	Code    string `json:"code"`
	Exact   string `json:"exact,omitempty"`
	Decimal string `json:"decimal,omitempty"`
	Rounded *bool  `json:"rounded,omitempty"`
}

func calculate(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := manifest.Actions[0].Input.Check(input); err != nil {
		return nil, err
	}
	var fields map[string]any
	if err := sdk.DecodeStrict(input, &fields); err != nil {
		return nil, err
	}
	expression := fields["expression"].(string)
	// The schema has already checked that this value is an exact safe integer.
	places, err := fields["places"].(json.Number).Float64()
	if err != nil || places < 0 || places > 40 || strings.TrimSpace(expression) == "" || !expressionText.MatchString(expression) {
		return nil, sdk.ErrRejected
	}
	p := parser{rest: expression}
	value := p.parse(1, 0)
	if p.peek() != 0 {
		p.fail("syntax")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.code != "" {
		return json.Marshal(answer{Code: p.code})
	}
	return json.Marshal(format(value, int(places)))
}

// Round only the presentation. Downstream settlement nodes use the fraction.
func format(value *big.Rat, places int) answer {
	if value.Num().BitLen() > maxBits || value.Denom().BitLen() > maxBits {
		return answer{Code: "limit"}
	}
	decimal := value.FloatString(places)
	if places > 0 {
		decimal = strings.TrimRight(strings.TrimRight(decimal, "0"), ".")
	}
	if decimal == "-0" {
		decimal = "0"
	}
	displayed, _ := new(big.Rat).SetString(decimal)
	rounded := value.Cmp(displayed) != 0
	return answer{Code: "ok", Exact: value.RatString(), Decimal: decimal, Rounded: &rounded}
}
