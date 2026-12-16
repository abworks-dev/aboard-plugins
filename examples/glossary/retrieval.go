// Package glossary locates glossary entries in the currently supplied documents.
package glossary

import (
	"context"
	_ "embed"
	"regexp"
	"strings"
	"unicode"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	wire "github.com/abworks-dev/aboard-host/pluginsdk/process"
)

//go:embed retrieval.go
var source []byte

var Release = "1.0.0"
var numbered = regexp.MustCompile(`^[0-9]{1,6}[.)] +`)

func Plugin() sdk.Retriever {
	m := sdk.Manifest{
		API: sdk.API, Package: sdk.Package{ID: "aboard.examples.glossary", Version: Release, Digest: wire.SHA(source)},
		Publisher: "abworks-dev", Source: "aboard-plugins/examples/glossary", License: "LicenseRef-Aboard", Platform: "windows-amd64",
		Slot: "knowledge", Provider: "glossary.prefix.v1", Contract: sdk.RetrievalContract, Label: "术语行首检索",
		Description: "按资料行首检索术语。术语表单独保存，不自动提供给检索进程。",
		Requires:    []string{}, Fields: []sdk.Field{{Key: "scope", Title: "检索范围", Default: "标题和正文", Choices: []string{"标题和正文", "仅标题", "仅正文"}}},
		Extensions:    sdk.Extensions{Format: sdk.ExtensionFormat, Page: "术语表", KeyLabel: "术语", ValueLabel: "释义", ValueType: "text", Scope: "both", Node: "search", Tool: "none"},
		Contributions: []sdk.Contribution{{Kind: "panel", Slot: "knowledge.settings", Renderer: "settings"}, {Kind: "action", Slot: "knowledge.settings", Renderer: "reset"}},
	}
	if Release == "1.1.0" {
		m.Description = "支持编号条目与列表行首。术语表单独保存，不自动提供给检索进程。"
		m.Extensions.Page = "术语与释义"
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
		if Release == "1.1.0" {
			tail = numbered.ReplaceAllString(tail, "")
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
