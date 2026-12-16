// Package wiki provides one versioned knowledge application. The term weights
// follow the public-domain FTS5 BM25 formula used in SAG Wiki's sag_rank.c
// (11b1026ecaf735d7c44047a4d370ee68ad43b1bc). Higher scores sort first here.
package wiki

import (
	"context"
	_ "embed"
	"math"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"github.com/abworks-dev/aboard-host/pluginsdk/process"
)

//go:embed wiki.go
var source []byte

func Plugin() sdk.Retriever {
	return sdk.Retriever{Search: search, Manifest: sdk.Manifest{
		API: sdk.API, Package: sdk.Package{ID: "aboard.knowledge.sag-wiki", Version: "1.0.0", Digest: process.SHA(source)},
		Publisher: "abworks-dev", Source: "aboard-plugins/knowledge/sag-wiki", License: "LicenseRef-Aboard",
		Platform: "windows-amd64", Slot: "knowledge", Provider: "sag.wiki.v1", Contract: sdk.RetrievalContract,
		Label: "SAG Wiki 知识库", Description: "阅读与整理资料，按段落或整篇正文建立任务索引，按相关性查找并核对原文。",
		Requires: []string{}, Contributions: sdk.KnowledgeContributions(sdk.LibraryPage),
		Fields: []sdk.Field{
			{Key: "scope", Title: "检索范围", Default: "标题和正文", Choices: []string{"标题和正文", "仅标题", "仅正文"}},
			{Key: "index", Title: "正文索引单位", Default: "按段落", Choices: []string{"按段落", "整篇正文"}},
			{Key: "match", Title: "关键词匹配", Default: "全部词项", Choices: []string{"全部词项", "任一词项", "原文短语"}},
		},
	}}
}

// Keep original byte boundaries even when lowercasing changes the byte length.
func terms(ctx context.Context, s string, emit func(string, sdk.Span)) error {
	start := -1
	flush := func(end int) {
		if start >= 0 {
			emit(strings.ToLower(s[start:end]), sdk.Span{Start: start, End: end})
			start = -1
		}
	}
	for i, r := range s {
		if err := ctx.Err(); err != nil {
			return err
		}
		if unicode.Is(unicode.Han, r) {
			flush(i)
			emit(string(r), sdk.Span{Start: i, End: i + utf8.RuneLen(r)})
		} else if unicode.IsNumber(r) || unicode.IsLetter(r) {
			if start < 0 {
				start = i
			}
		} else {
			flush(i)
		}
	}
	flush(len(s))
	return ctx.Err()
}

type posting struct{ unit, count int }
type section struct {
	document, length, distinct int
	title, literal             bool
	span                       sdk.Span
	score                      float64
}

// Only query terms need postings. All nonempty units contribute to document
// frequencies and average length. Nothing survives this one-shot invocation.
func search(ctx context.Context, in sdk.Input) ([]sdk.Match, error) {
	query := strings.TrimSpace(in.Query)
	if query == "" || !utf8.ValidString(in.Query) || len(query) > 4096 {
		return nil, sdk.ErrConfig
	}
	var order []string
	index := map[string][]posting{}
	if err := terms(ctx, query, func(word string, _ sdk.Span) {
		if _, ok := index[word]; !ok {
			order = append(order, word)
			index[word] = nil
		}
	}); err != nil {
		return nil, err
	}
	mode := in.Option("match")
	if mode != "原文短语" && len(order) == 0 {
		return nil, sdk.ErrConfig
	}
	var units []section
	var total, postings int
	add := func(doc int, title bool, offset int, text string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.TrimSpace(text) == "" {
			return nil
		}
		if len(units) >= 65536 {
			return sdk.ErrConfig
		}
		u := section{document: doc, title: title}
		if pos := strings.Index(text, query); pos >= 0 {
			u.literal = true
			u.span = sdk.Span{Start: offset + pos, End: offset + pos + len(query)}
		}
		err := terms(ctx, text, func(word string, span sdk.Span) {
			u.length++
			list, wanted := index[word]
			if !wanted {
				return
			}
			if n := len(list); n > 0 && list[n-1].unit == len(units) {
				list[n-1].count++
				return
			}
			if !u.literal && u.distinct == 0 {
				u.span = sdk.Span{Start: offset + span.Start, End: offset + span.End}
			}
			u.distinct++
			postings++
			index[word] = append(list, posting{unit: len(units), count: 1})
		})
		if err != nil {
			return err
		}
		if postings > 262144 {
			return sdk.ErrConfig
		}
		total += u.length
		units = append(units, u)
		return nil
	}
	for i, d := range in.Documents {
		if !utf8.ValidString(d.Title) || !utf8.ValidString(d.Body) {
			return nil, sdk.ErrConfig
		}
		if in.Option("scope") != "仅正文" {
			if err := add(i, true, 0, d.Title); err != nil {
				return nil, err
			}
		}
		if in.Option("scope") == "仅标题" {
			continue
		}
		for start := 0; start < len(d.Body); {
			end := len(d.Body)
			if in.Option("index") == "按段落" {
				if n := strings.IndexAny(d.Body[start:], "\r\n"); n >= 0 {
					end = start + n
				}
			}
			if err := add(i, false, start, d.Body[start:end]); err != nil {
				return nil, err
			}
			start = end + 1
		}
	}
	n := float64(len(units))
	if n == 0 {
		return nil, ctx.Err()
	}
	average := float64(max(total, 1)) / n
	for _, word := range order {
		list := index[word]
		df := float64(len(list))
		idf := math.Log((n - df + .5) / (df + .5))
		if idf <= 0 {
			idf = 1e-6
		}
		for _, p := range list {
			u := &units[p.unit]
			tf := float64(p.count)
			u.score += idf * tf * 2.2 / (tf + 1.2*(.25+.75*float64(u.length)/average))
		}
	}
	best := make([]sdk.Match, len(in.Documents))
	for _, u := range units {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch mode {
		case "全部词项":
			if u.distinct != len(order) {
				continue
			}
		case "任一词项":
			if u.distinct == 0 {
				continue
			}
		case "原文短语":
			if !u.literal {
				continue
			}
			u.score++
		default:
			return nil, sdk.ErrConfig
		}
		if best[u.document].Score >= u.score {
			continue
		}
		match := sdk.Match{Index: u.document, Score: u.score}
		span := u.span
		if u.title {
			match.Title = &span
		} else {
			match.Body = &span
		}
		best[u.document] = match
	}
	var out []sdk.Match
	for _, h := range best {
		if h.Score > 0 {
			out = append(out, h)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out, nil
}
