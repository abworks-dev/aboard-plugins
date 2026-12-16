// Package outline adapts the original line-prefix example for list items.
package outline

import (
	"context"
	_ "embed"
	"strings"
	"unicode"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	wire "github.com/abworks-dev/aboard-host/pluginsdk/process"
)

//go:embed retrieval.go
var source []byte

func Plugin() sdk.Retriever {
	m := sdk.Manifest{
		API: sdk.API, Package: sdk.Package{ID: "aboard.examples.outline", Version: "2.0.0", Digest: wire.SHA(source)},
		Publisher: "abworks-dev", Source: "aboard-plugins/examples/outline", License: "LicenseRef-Aboard", Platform: "windows-amd64",
		Slot: "knowledge", Provider: "outline.prefix.v1", Contract: sdk.RetrievalContract, Label: "列表行首检索",
		Description: "在原有列表符号外，支持 1. 和 2) 等数字列表，保留原文位置。",
		Requires:    []string{}, Fields: []sdk.Field{{Key: "scope", Title: "检索范围", Default: "标题和正文", Choices: []string{"标题和正文", "仅标题", "仅正文"}}},
		Contributions: []sdk.Contribution{{Kind: "panel", Slot: "knowledge.settings", Renderer: "settings"}, {Kind: "action", Slot: "knowledge.settings", Renderer: "reset"}},
	}
	return sdk.Retriever{Manifest: m, Search: search}
}

func locate(ctx context.Context, text, q string) *sdk.Span {
	offset := 0
	for line := range strings.SplitSeq(text, "\n") {
		if ctx.Err() != nil {
			return nil
		}
		tail := strings.TrimLeftFunc(line, unicode.IsSpace)
		for _, marker := range []string{"- ", "* ", "• "} {
			if value, ok := strings.CutPrefix(tail, marker); ok {
				tail = strings.TrimLeftFunc(value, unicode.IsSpace)
				break
			}
		}
		numbered := strings.TrimLeft(tail, "0123456789")
		if len(numbered) < len(tail) && (strings.HasPrefix(numbered, ". ") || strings.HasPrefix(numbered, ") ")) {
			tail = strings.TrimLeftFunc(numbered[2:], unicode.IsSpace)
		}
		if strings.HasPrefix(tail, q) {
			start := offset + len(line) - len(tail)
			return &sdk.Span{Start: start, End: start + len(q)}
		}
		offset += len(line) + 1
	}
	return nil
}
func search(ctx context.Context, in sdk.Input) ([]sdk.Match, error) {
	q := strings.TrimSpace(in.Query)
	if q == "" {
		return nil, sdk.ErrConfig
	}
	var out []sdk.Match
	for i, d := range in.Documents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m := sdk.Match{Index: i, Score: 1}
		if in.Option("scope") != "仅正文" {
			m.Title = locate(ctx, d.Title, q)
		}
		if in.Option("scope") != "仅标题" {
			m.Body = locate(ctx, d.Body, q)
		}
		if m.Title != nil || m.Body != nil {
			out = append(out, m)
		}
	}
	return out, ctx.Err()
}
