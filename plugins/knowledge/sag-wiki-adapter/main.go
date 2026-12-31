// SPDX-License-Identifier: Apache-2.0
package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const actionID = "external.knowledge.sag.retrieve"

var errInvalidSearch = errors.New("invalid SAG Wiki fast search")

type request struct {
	Query       string `json:"query"`
	Limit       int    `json:"limit"`
	SourceCount int    `json:"sourceCount"`
}

type plan struct {
	Query          string `json:"query"`
	Mode           string `json:"mode"`
	Limit          int    `json:"limit"`
	SourceCount    int    `json:"sourceCount"`
	ServiceVersion string `json:"serviceVersion"`
}

func prepare(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var req request
	if sdk.DecodeStrict(raw, &req) != nil ||
		req.Limit < 1 || req.Limit > 10 || req.SourceCount < 1 || req.SourceCount > 50 ||
		strings.IndexFunc(req.Query, unicode.IsControl) >= 0 {
		return nil, errInvalidSearch
	}
	req.Query = strings.TrimSpace(req.Query)
	if req.Query == "" || utf8.RuneCountInString(req.Query) > 512 {
		return nil, errInvalidSearch
	}
	// The Host checks this plan against the original selection before it binds
	// any paths. The count never grants access to a source.
	return json.Marshal(plan{
		Query: req.Query, Mode: "fast", Limit: req.Limit,
		SourceCount: req.SourceCount, ServiceVersion: "1.0.5",
	})
}

func main() {
	if len(os.Args) != 1 {
		os.Exit(2)
	}
	if err := sdk.Serve(context.Background(), os.Stdin, os.Stdout, map[string]sdk.Handler{actionID: prepare}); err != nil {
		os.Exit(1)
	}
}
