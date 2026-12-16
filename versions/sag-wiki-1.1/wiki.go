// Package wiki follows SAG Wiki's public-domain FTS5 BM25 formula from
// sag_rank.c (11b1026ecaf735d7c44047a4d370ee68ad43b1bc), higher score first.
package wiki

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/json"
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
	// Only the packer supplies the actual layout. The worker advertises the
	// supported protocol without reading any installed resource or Host path.
	supported, err := (sdk.Frontend{Format: sdk.FrontendFormat, Layout: "stack", Navigation: []string{"library", "lookup", "question"}, Index: []string{"versions", "policy", "storage"}}).Contributions()
	if err != nil {
		panic(err)
	}
	return sdk.Retriever{Search: search, Manifest: sdk.Manifest{
		API: sdk.API, Package: sdk.Package{ID: "aboard.knowledge.sag-wiki", Version: "1.1.0", Digest: process.SHA(source)},
		Publisher: "abworks-dev", Source: "aboard-plugins/versions/sag-wiki-1.1", License: "LicenseRef-Aboard", Platform: "windows-amd64", Slot: "knowledge", Provider: "sag.wiki.v1", Contract: sdk.RetrievalContract,
		Label: "SAG Wiki 知识库", Description: "按任务查找资料、核对出处，可在本机加密保存索引。", Requires: []string{}, Contributions: supported,
		Fields: []sdk.Field{
			{Key: "scope", Title: "检索范围", Default: "标题和正文", Choices: []string{"标题和正文", "仅标题", "仅正文"}},
			{Key: "index", Title: "正文索引单位", Default: "按段落", Choices: []string{"按段落", "整篇正文"}},
			{Key: "match", Title: "关键词匹配", Default: "全部词项", Choices: []string{"全部词项", "任一词项", "原文短语"}},
			{Key: "retention", Title: "索引保存方式", Default: "仅本次", Choices: []string{"仅本次", "跨启动复用"}},
		}}}
}

// Byte offsets always refer to unmodified UTF-8, including case folding that
// changes the encoded length. Han characters are separate terms.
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

type section struct {
	doc, start, end, length int
	title                   bool
}
type posting struct{ unit, count, start, end int }
type corpus struct {
	units []section
	total int
	words map[string][]posting
}

func (s section) field(in sdk.Input) string {
	d := in.Documents[s.doc]
	if s.title {
		return d.Title
	}
	return d.Body
}

func build(ctx context.Context, in sdk.Input, wanted map[string]bool) (corpus, error) {
	c := corpus{words: make(map[string][]posting)}
	size := 0
	add := func(doc int, title bool, start int, text string) error {
		if strings.TrimSpace(text) == "" {
			return ctx.Err()
		}
		if len(c.units) >= 65536 {
			return sdk.ErrConfig
		}
		unit := section{doc, start, start + len(text), 0, title}
		err := terms(ctx, text, func(word string, r sdk.Span) {
			unit.length++
			if wanted != nil && !wanted[word] || size > 262144 {
				return
			}
			list := c.words[word]
			if n := len(list); n > 0 && list[n-1].unit == len(c.units) {
				list[n-1].count++
				return
			}
			size++
			c.words[word] = append(list, posting{len(c.units), 1, start + r.Start, start + r.End})
		})
		if err != nil {
			return err
		}
		if size > 262144 {
			return sdk.ErrConfig
		}
		c.total += unit.length
		c.units = append(c.units, unit)
		return nil
	}
	for i, d := range in.Documents {
		if !utf8.ValidString(d.Title) || !utf8.ValidString(d.Body) {
			return c, sdk.ErrConfig
		}
		if in.Option("scope") != "仅正文" {
			if err := add(i, true, 0, d.Title); err != nil {
				return c, err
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
				return c, err
			}
			start = end + 1
		}
	}
	return c, ctx.Err()
}

// Compact, deterministic term -> (section, count, first byte range) lists.
// No query or result is persisted. The fingerprint excludes only the query.
func fingerprint(in sdk.Input) [32]byte {
	raw, _ := json.Marshal([]any{"wiki.postings/1", in.Documents, in.Settings})
	return sha256.Sum256(raw)
}
func (c corpus) encode(in sdk.Input) []byte {
	key := fingerprint(in)
	raw := append([]byte{}, key[:]...)
	put := func(nums ...int) {
		for _, n := range nums {
			raw = binary.AppendUvarint(raw, uint64(n))
		}
	}
	put(len(c.units))
	for _, u := range c.units {
		field := 2 * u.doc
		if u.title {
			field++
		}
		put(field, u.start, u.end, u.length)
	}
	words := make([]string, 0, len(c.words))
	for w := range c.words {
		words = append(words, w)
	}
	sort.Strings(words)
	for _, w := range words {
		list := c.words[w]
		put(len(w))
		raw = append(raw, w...)
		put(len(list))
		for _, p := range list {
			put(p.unit, p.count, p.start, p.end)
		}
		if len(raw) > sdk.MaxIndexBytes-32 {
			return nil
		}
	}
	sum := sha256.Sum256(raw)
	return append(raw, sum[:]...)
}
func decode(ctx context.Context, in sdk.Input, raw []byte) (corpus, error) {
	c := corpus{words: map[string][]posting{}}
	key := fingerprint(in)
	if len(raw) < 65 || len(raw) > sdk.MaxIndexBytes || !bytes.Equal(raw[:32], key[:]) {
		return c, sdk.ErrConfig
	}
	last := len(raw) - 32
	sum := sha256.Sum256(raw[:last])
	if !bytes.Equal(sum[:], raw[last:]) {
		return c, sdk.ErrConfig
	}
	raw = raw[32:last]
	bad := false
	take := func() int {
		v, n := binary.Uvarint(raw)
		if n <= 0 || v > sdk.MaxIndexBytes {
			bad = true
			return 0
		}
		raw = raw[n:]
		return int(v)
	}
	n := take()
	if n > 65536 || n > len(raw)/4 {
		return c, sdk.ErrConfig
	}
	for range n {
		field := take()
		u := section{field / 2, take(), take(), take(), field%2 == 1}
		if bad || u.doc >= len(in.Documents) || u.start >= u.end || u.end > len(u.field(in)) || u.length > u.end-u.start {
			return c, sdk.ErrConfig
		}
		c.units = append(c.units, u)
		c.total += u.length
	}
	previous := ""
	count := 0
	for len(raw) > 0 {
		if err := ctx.Err(); err != nil {
			return c, err
		}
		l := take()
		if bad || l == 0 || l > len(raw) {
			return c, sdk.ErrConfig
		}
		w := string(raw[:l])
		raw = raw[l:]
		size := take()
		count += size
		if bad || w <= previous || !utf8.ValidString(w) || size == 0 || size > n || size > len(raw)/4 || count > 262144 {
			return c, sdk.ErrConfig
		}
		previous = w
		list := make([]posting, size)
		prior := -1
		for i := range list {
			p := posting{take(), take(), take(), take()}
			if bad || p.unit <= prior || p.unit >= n {
				return c, sdk.ErrConfig
			}
			u := c.units[p.unit]
			if p.count == 0 || p.count > u.length || p.start < u.start || p.end > u.end || p.start >= p.end || strings.ToLower(u.field(in)[p.start:p.end]) != w {
				return c, sdk.ErrConfig
			}
			list[i] = p
			prior = p.unit
		}
		c.words[w] = list
	}
	if bad {
		return c, sdk.ErrConfig
	}
	return c, ctx.Err()
}

func search(ctx context.Context, in sdk.Input) ([]sdk.Match, error) {
	q := strings.TrimSpace(in.Query)
	if q == "" || !utf8.ValidString(in.Query) || len(q) > 4096 {
		return nil, sdk.ErrConfig
	}
	var order []string
	wanted := map[string]bool{}
	if err := terms(ctx, q, func(w string, _ sdk.Span) {
		if !wanted[w] {
			order = append(order, w)
			wanted[w] = true
		}
	}); err != nil {
		return nil, err
	}
	mode := in.Option("match")
	if mode != "原文短语" && len(order) == 0 {
		return nil, sdk.ErrConfig
	}
	var c corpus
	var err error
	if x := in.Index; x != nil {
		if len(x.Previous) > 0 {
			c, err = decode(ctx, in, x.Previous)
			x.Reused = err == nil
		} else {
			c, err = build(ctx, in, nil)
			if err == nil {
				x.Built = c.encode(in)
			}
			if x.BuildOnly {
				if err == nil && len(x.Built) == 0 {
					err = sdk.ErrConfig
				}
				return nil, err
			}
			if err == sdk.ErrConfig {
				c, err = build(ctx, in, wanted)
			}
		}
	} else {
		c, err = build(ctx, in, wanted)
	}
	if err != nil || len(c.units) == 0 {
		return nil, err
	}
	type score struct {
		weight   float64
		distinct int
		span     sdk.Span
	}
	scores := make([]score, len(c.units))
	n := float64(len(c.units))
	avg := float64(max(c.total, 1)) / n
	for _, word := range order {
		list := c.words[word]
		df := float64(len(list))
		idf := math.Log((n - df + .5) / (df + .5))
		if idf <= 0 {
			idf = 1e-6
		}
		for _, p := range list {
			s := &scores[p.unit]
			tf := float64(p.count)
			s.weight += idf * tf * 2.2 / (tf + 1.2*(.25+.75*float64(c.units[p.unit].length)/avg))
			if s.distinct == 0 || p.start < s.span.Start {
				s.span = sdk.Span{Start: p.start, End: p.end}
			}
			s.distinct++
		}
	}
	best := make([]sdk.Match, len(in.Documents))
	for i, u := range c.units {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s := scores[i]
		if mode == "全部词项" && s.distinct != len(order) || mode == "任一词项" && s.distinct == 0 {
			continue
		}
		pos := strings.Index(u.field(in)[u.start:u.end], q)
		if mode == "原文短语" {
			if pos < 0 {
				continue
			}
			s.weight++
		}
		if pos >= 0 {
			s.span = sdk.Span{Start: u.start + pos, End: u.start + pos + len(q)}
		}
		if best[u.doc].Score >= s.weight {
			continue
		}
		m := sdk.Match{Index: u.doc, Score: s.weight}
		if u.title {
			m.Title = &s.span
		} else {
			m.Body = &s.span
		}
		best[u.doc] = m
	}
	var hits []sdk.Match
	for _, m := range best {
		if m.Score > 0 {
			hits = append(hits, m)
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	return hits, nil
}
