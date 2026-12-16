// Package passages ranks authorized paragraphs with the SAG Wiki BM25 formula.
// Formula adapted from SQLite FTS5 (public domain) as used in SAG Wiki
// 11b1026ecaf735d7c44047a4d370ee68ad43b1bc, core/native/sag_rank.c.
// Local tokenization uses the original byte offsets. Keep positive scores
// because the SDK ranks high scores first.
package passages

import (
	"context"
	_ "embed"
	"math"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	wire "github.com/abworks-dev/aboard-host/pluginsdk/process"
)

//go:embed retrieval.go
var source []byte

func Plugin() sdk.Retriever {
	return sdk.Retriever{
		Manifest: sdk.Manifest{
			API: sdk.API,
			Package: sdk.Package{
				ID: "aboard.knowledge.passages", Version: "1.0.0",
				Digest: wire.SHA(source),
			},
			Publisher: "abworks-dev",
			Source:    "aboard-plugins/knowledge/passages",
			License:   "LicenseRef-Aboard",
			Platform:  "windows-amd64",
			Slot:      "knowledge",
			Provider:  "sag.passage.v1",
			Contract:  sdk.RetrievalContract,
			Label:     "SAG 段落检索",
			Description: "仅检索本次输入，以非空正文行为段落，" +
				"按 BM25 评分返回每份资料的最佳原词位置。",
			Requires: []string{},
			Fields: []sdk.Field{{
				Key: "scope", Title: "检索范围", Default: "标题和正文",
				Choices: []string{"标题和正文", "仅标题", "仅正文"},
			}},
			Contributions: []sdk.Contribution{
				{Kind: "panel", Slot: "knowledge.settings", Renderer: "settings"},
				{Kind: "action", Slot: "knowledge.settings", Renderer: "reset"},
			},
		},
		Search: search,
	}
}

type token struct {
	word       string
	start, end int
}

// Han runes are individual terms. Other letters and numbers form words.
// Positions always refer to the original UTF-8 string, before case folding.
func tokenize(ctx context.Context, text string) ([]token, error) {
	var out []token
	start := -1
	flush := func(end int) {
		if start >= 0 {
			out = append(out, token{
				word: strings.ToLower(text[start:end]), start: start, end: end,
			})
			start = -1
		}
	}
	for at, r := range text {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if unicode.Is(unicode.Han, r) {
			flush(at)
			out = append(out, token{
				word: string(r), start: at, end: at + utf8.RuneLen(r),
			})
		} else if unicode.IsLetter(r) || unicode.IsNumber(r) {
			if start < 0 {
				start = at
			}
		} else {
			flush(at)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	flush(len(text))
	return out, nil
}

type paragraph struct {
	document int
	title    bool
	length   int
	freq     map[string]int
	first    *sdk.Span
}

// The corpus consists of permitted nonempty title fields and body lines.
// Title and body are always separate scoring units. Query terms use OR
// matching; repeated query terms do not increase their weight.
func search(ctx context.Context, in sdk.Input) ([]sdk.Match, error) {
	if ctx == nil {
		return nil, sdk.ErrConfig
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	scope := in.Option("scope")
	if scope == "" {
		scope = "标题和正文"
	}
	if scope != "标题和正文" && scope != "仅标题" && scope != "仅正文" {
		return nil, sdk.ErrConfig
	}
	if !utf8.ValidString(in.Query) {
		return nil, sdk.ErrConfig
	}
	query, err := tokenize(ctx, in.Query)
	if err != nil {
		return nil, err
	}
	terms := make(map[string]bool)
	for _, t := range query {
		terms[t.word] = true
	}
	if len(terms) == 0 {
		return nil, sdk.ErrConfig
	}
	ordered := make([]string, 0, len(terms))
	for word := range terms {
		ordered = append(ordered, word)
	}
	sort.Strings(ordered)

	var corpus []paragraph
	paragraphs := 0
	total := 0
	df := make(map[string]int)
	add := func(document int, title bool, offset int, text string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.TrimSpace(text) == "" {
			return nil
		}
		words, err := tokenize(ctx, text)
		if err != nil {
			return err
		}
		p := paragraph{
			document: document, title: title,
			length: len(words),
		}
		for _, t := range words {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !terms[t.word] {
				continue
			}
			if p.freq == nil {
				p.freq = make(map[string]int)
			}
			p.freq[t.word]++
			if p.first == nil {
				p.first = &sdk.Span{Start: offset + t.start, End: offset + t.end}
				// Highlight the complete literal phrase when present, including Han words.
				raw := strings.TrimSpace(in.Query)
				if strings.HasPrefix(text[t.start:], raw) {
					p.first.End = offset + t.start + len(raw)
				}
			}
		}
		for word := range p.freq {
			df[word]++
		}
		total += p.length
		paragraphs++
		if p.first != nil {
			// Refuse extreme line counts rather than allowing a partial result.
			if len(corpus) >= 65536 {
				return sdk.ErrConfig
			}
			corpus = append(corpus, p)
		}
		return nil
	}

	for i, d := range in.Documents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !utf8.ValidString(d.Title) || !utf8.ValidString(d.Body) {
			return nil, sdk.ErrConfig
		}
		if scope != "仅正文" {
			if err := add(i, true, 0, d.Title); err != nil {
				return nil, err
			}
		}
		if scope != "仅标题" {
			// Recognize LF, CRLF and CR without normalizing the source string.
			start := 0
			for at := 0; at < len(d.Body); at++ {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if d.Body[at] != '\r' && d.Body[at] != '\n' {
					continue
				}
				if err := add(i, false, start, d.Body[start:at]); err != nil {
					return nil, err
				}
				if d.Body[at] == '\r' && at+1 < len(d.Body) && d.Body[at+1] == '\n' {
					at++
				}
				start = at + 1
			}
			if err := add(i, false, start, d.Body[start:]); err != nil {
				return nil, err
			}
		}
	}
	if total == 0 || len(corpus) == 0 {
		return nil, ctx.Err()
	}

	n := float64(paragraphs)
	average := float64(total) / n
	idf := make(map[string]float64, len(terms))
	for _, word := range ordered {
		count := float64(df[word])
		value := math.Log((n - count + .5) / (count + .5))
		if value <= 0 {
			value = 1e-6
		}
		idf[word] = value
	}

	best := make([]sdk.Match, len(in.Documents))
	found := make([]bool, len(in.Documents))
	for _, p := range corpus {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		score := 0.0
		words := make([]string, 0, len(p.freq))
		for word := range p.freq {
			words = append(words, word)
		}
		sort.Strings(words)
		for _, word := range words {
			tf := float64(p.freq[word])
			score += idf[word] * tf * (1.2 + 1) /
				(tf + 1.2*(1-.75+.75*float64(p.length)/average))
		}
		// Equal paragraphs keep the earlier unit: title first, then body lines
		// in source order. Only one original-word span is returned per document.
		if found[p.document] && score <= best[p.document].Score {
			continue
		}
		match := sdk.Match{Index: p.document, Score: score}
		span := &sdk.Span{Start: p.first.Start, End: p.first.End}
		if p.title {
			match.Title = span
		} else {
			match.Body = span
		}
		best[p.document], found[p.document] = match, true
	}
	var out []sdk.Match
	for i, match := range best {
		if found[i] {
			out = append(out, match)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Score > out[j].Score
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
