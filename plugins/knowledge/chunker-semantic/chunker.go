package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

const (
	strategyMarkdownHeading = "markdown-heading"
	strategyHeadingAware    = "heading-aware"
	strategySlidingWindow   = "sliding-window"
	strategyRecursive       = "recursive"
	strategyParentChild     = "parent-child"

	defaultMaxRunes     = 512
	defaultOverlapRunes = 64
	minMaxRunes         = 16
	maxAllowedRunes     = 16384
	maxRawBytes         = 16 << 20
	maxChunksHardLimit  = 10000
)

var (
	errChunkBinding = errors.New("invalid Knowledge chunk binding")
	errChunkRequest = errors.New("invalid Knowledge chunk request")
	errChunkPolicy  = errors.New("invalid Knowledge chunk policy")
	errChunkBudget  = errors.New("Knowledge chunk budget exceeded")
	errChunkBounds  = errors.New("emitted chunk violates UTF-8 byte boundary invariants")
)

func handle(ctx context.Context, frame knowledge.PluginRequest) (knowledge.PluginResult, error) {
	if frame.Operation != "chunk" || frame.Chunk == nil ||
		frame.Source != nil || frame.Index != nil || frame.Retrieval != nil || frame.Rerank != nil {
		return knowledge.PluginResult{}, knowledge.ErrPluginProtocol
	}
	result := knowledge.PluginResult{
		Version:             frame.Version,
		Operation:           frame.Operation,
		Generation:          frame.Generation,
		PackageDigest:       frame.PackageDigest,
		ConfigurationDigest: frame.ConfigurationDigest,
		Status:              "ok",
	}
	chunked, err := chunkDocument(ctx, frame)
	if err != nil {
		result.Status, result.Error = "error", err.Error()
		return result, nil
	}
	result.Chunk = &chunked
	if _, err := knowledge.EncodePluginFrame(result); err != nil {
		result.Chunk = nil
		result.Status, result.Error = "error", "Knowledge chunk result exceeds the frame budget"
	}
	return result, nil
}

type normalizedPolicy struct {
	strategy         string
	maxRunes         int
	overlapRunes     int
	preserveHeadings bool
	fingerprint      string
}

func normalizePolicy(p knowledge.PluginChunkPolicy) (normalizedPolicy, error) {
	strategy := strings.ToLower(strings.TrimSpace(p.Strategy))
	switch strategy {
	case "", strategyMarkdownHeading, strategyHeadingAware:
		strategy = strategyMarkdownHeading
	case strategySlidingWindow, strategyRecursive:
		strategy = strategySlidingWindow
	case strategyParentChild:
		strategy = strategyParentChild
	default:
		return normalizedPolicy{}, errChunkPolicy
	}

	maxRunes := p.MaxRunes
	if maxRunes == 0 {
		maxRunes = defaultMaxRunes
	}
	if maxRunes < minMaxRunes || maxRunes > maxAllowedRunes {
		return normalizedPolicy{}, errChunkPolicy
	}

	overlap := p.OverlapRunes
	if overlap < 0 {
		return normalizedPolicy{}, errChunkPolicy
	}
	if overlap == 0 && p.MaxRunes == 0 {
		overlap = min(defaultOverlapRunes, maxRunes/4)
	}
	if overlap >= maxRunes {
		return normalizedPolicy{}, errChunkPolicy
	}

	preserve := p.PreserveHeadings
	if strategy == strategyMarkdownHeading && p.Strategy == "" {
		preserve = true
	}

	fpRaw := fmt.Sprintf("strategy=%s|maxRunes=%d|overlapRunes=%d|preserveHeadings=%t", strategy, maxRunes, overlap, preserve)
	sum := sha256.Sum256([]byte(fpRaw))
	return normalizedPolicy{
		strategy:         strategy,
		maxRunes:         maxRunes,
		overlapRunes:     overlap,
		preserveHeadings: preserve,
		fingerprint:      hex.EncodeToString(sum[:6]),
	}, nil
}

func chunkDocument(ctx context.Context, frame knowledge.PluginRequest) (knowledge.PluginChunkResult, error) {
	if ctx == nil {
		return knowledge.PluginChunkResult{}, errChunkRequest
	}
	in := frame.Chunk
	if frame.Version != knowledge.PluginProtocolVersion || !validID(frame.Generation, 128) ||
		!validDigest(frame.PackageDigest) || !validDigest(frame.ConfigurationDigest) ||
		!validDigest(in.PackageDigest) || !validDigest(in.ConfigDigest) ||
		frame.PackageDigest != in.PackageDigest || frame.ConfigurationDigest != in.ConfigDigest {
		return knowledge.PluginChunkResult{}, errChunkBinding
	}
	if !validID(in.WorkspaceID, 128) || !validID(in.PrincipalID, 128) ||
		!validID(in.SourceID, 128) || in.Version < 1 || !validDigest(in.ContentDigest) ||
		in.Budget.MaxBytes < 0 || in.Budget.MaxResults < 0 || in.Budget.Timeout < 0 ||
		len(in.Raw) == 0 || !utf8.ValidString(in.Raw) || strings.ContainsRune(in.Raw, 0) ||
		strings.TrimSpace(in.Raw) == "" {
		return knowledge.PluginChunkResult{}, errChunkRequest
	}
	if in.Budget.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(in.Budget.Timeout))
		defer cancel()
	}

	limitBytes := int64(maxRawBytes)
	if in.Budget.MaxBytes > 0 {
		limitBytes = min(limitBytes, in.Budget.MaxBytes)
	}
	if int64(len(in.Raw)) > limitBytes {
		return knowledge.PluginChunkResult{}, errChunkBudget
	}

	limitChunks := maxChunksHardLimit
	if in.Budget.MaxResults > 0 {
		limitChunks = min(limitChunks, in.Budget.MaxResults)
	}

	policy, err := normalizePolicy(in.Policy)
	if err != nil {
		return knowledge.PluginChunkResult{}, err
	}

	var chunks []knowledge.PluginChunk
	switch policy.strategy {
	case strategySlidingWindow:
		chunks, err = chunkSlidingWindow(ctx, in.Raw, 0, len(in.Raw), policy.maxRunes, policy.overlapRunes, nil, "", limitChunks)
	case strategyMarkdownHeading:
		chunks, err = chunkMarkdownHeadings(ctx, in.Raw, policy, limitChunks)
	case strategyParentChild:
		chunks, err = chunkParentChild(ctx, in.Raw, policy, limitChunks)
	default:
		return knowledge.PluginChunkResult{}, errChunkPolicy
	}
	if err != nil {
		return knowledge.PluginChunkResult{}, err
	}
	if len(chunks) == 0 {
		return knowledge.PluginChunkResult{}, errChunkRequest
	}
	if err := validateEmittedChunks(in.Raw, chunks); err != nil {
		return knowledge.PluginChunkResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return knowledge.PluginChunkResult{}, err
	}
	return knowledge.PluginChunkResult{
		GenerationID:  frame.Generation,
		SourceID:      in.SourceID,
		Version:       in.Version,
		ContentDigest: in.ContentDigest,
		PackageDigest: in.PackageDigest,
		ConfigDigest:  in.ConfigDigest,
		Chunks:        chunks,
		Summary: fmt.Sprintf(
			"chunked source=%s version=%d strategy=%s policy=%s chunks=%d bytes=%d",
			in.SourceID, in.Version, policy.strategy, policy.fingerprint, len(chunks), len(in.Raw),
		),
	}, nil
}

type mdSection struct {
	startByte   int
	endByte     int
	headingPath []string
}

type headingEntry struct {
	level int
	title string
}

func parseMarkdownSections(raw string) []mdSection {
	var sections []mdSection
	var stack []headingEntry
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0

	curStart := 0
	var curPath []string
	hasHeading := false

	offset := 0
	for offset < len(raw) {
		lineStart := offset
		nl := strings.IndexByte(raw[offset:], '\n')
		var lineEnd int
		if nl < 0 {
			lineEnd = len(raw)
			offset = len(raw)
		} else {
			lineEnd = offset + nl
			offset = lineEnd + 1
		}
		line := strings.TrimSuffix(raw[lineStart:lineEnd], "\r")
		trimmedLeft := strings.TrimLeft(line, " \t")

		if ch, count := detectFence(trimmedLeft); count >= 3 {
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLen = count
			} else if ch == fenceChar && count >= fenceLen && strings.TrimSpace(trimmedLeft[count:]) == "" {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}
		if inFence {
			continue
		}
		if level, title, ok := parseATXHeading(trimmedLeft); ok {
			if lineStart > curStart && strings.TrimSpace(raw[curStart:lineStart]) != "" {
				sections = append(sections, mdSection{
					startByte:   curStart,
					endByte:     lineStart,
					headingPath: cloneStrings(curPath),
				})
			}
			for len(stack) > 0 && stack[len(stack)-1].level >= level {
				stack = stack[:len(stack)-1]
			}
			stack = append(stack, headingEntry{level: level, title: title})
			curPath = make([]string, len(stack))
			for i, item := range stack {
				curPath[i] = item.title
			}
			curStart = lineStart
			hasHeading = true
		}
	}
	if len(raw) > curStart && strings.TrimSpace(raw[curStart:]) != "" {
		sections = append(sections, mdSection{
			startByte:   curStart,
			endByte:     len(raw),
			headingPath: cloneStrings(curPath),
		})
	}
	if !hasHeading && len(sections) == 0 && strings.TrimSpace(raw) != "" {
		sections = append(sections, mdSection{startByte: 0, endByte: len(raw)})
	}
	return sections
}

func detectFence(trimmed string) (byte, int) {
	if len(trimmed) < 3 {
		return 0, 0
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0
	}
	count := 0
	for count < len(trimmed) && trimmed[count] == ch {
		count++
	}
	return ch, count
}

func parseATXHeading(trimmed string) (int, string, bool) {
	level := 0
	for level < len(trimmed) && level < 6 && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level >= len(trimmed) {
		return 0, "", false
	}
	if trimmed[level] != ' ' && trimmed[level] != '\t' {
		return 0, "", false
	}
	title := strings.TrimSpace(trimmed[level:])
	title = strings.TrimRight(title, "#")
	title = strings.TrimSpace(title)
	if title == "" {
		return 0, "", false
	}
	return level, title, true
}

func chunkMarkdownHeadings(ctx context.Context, raw string, policy normalizedPolicy, limitChunks int) ([]knowledge.PluginChunk, error) {
	sections := parseMarkdownSections(raw)
	out := make([]knowledge.PluginChunk, 0, len(sections))
	for _, sec := range sections {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var path []string
		if policy.preserveHeadings {
			path = sec.headingPath
		}
		remaining := limitChunks - len(out)
		if remaining <= 0 {
			return nil, errChunkBudget
		}
		part, err := chunkSlidingWindow(ctx, raw, sec.startByte, sec.endByte, policy.maxRunes, policy.overlapRunes, path, "", remaining)
		if err != nil {
			return nil, err
		}
		out = append(out, part...)
	}
	return out, nil
}

func chunkParentChild(ctx context.Context, raw string, policy normalizedPolicy, limitChunks int) ([]knowledge.PluginChunk, error) {
	parentMax := min(policy.maxRunes*3, maxAllowedRunes)
	parentOverlap := min(policy.overlapRunes, parentMax/4)
	sections := parseMarkdownSections(raw)

	var out []knowledge.PluginChunk
	parentSeq := 0
	for _, sec := range sections {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var path []string
		if policy.preserveHeadings || len(sec.headingPath) > 0 {
			path = sec.headingPath
		}
		remaining := limitChunks - len(out)
		if remaining <= 0 {
			return nil, errChunkBudget
		}
		parents, err := chunkSlidingWindow(ctx, raw, sec.startByte, sec.endByte, parentMax, parentOverlap, path, "", remaining)
		if err != nil {
			return nil, err
		}
		for _, parent := range parents {
			parentSeq++
			parentID := fmt.Sprintf("parent-%d", parentSeq)
			if len(out)+1 > limitChunks {
				return nil, errChunkBudget
			}
			out = append(out, parent)

			if utf8.RuneCountInString(parent.Text) <= policy.maxRunes {
				// Emit a single child linked to this parent when the parent already fits maxRunes.
				if len(out)+1 > limitChunks {
					return nil, errChunkBudget
				}
				child := parent
				child.ParentChunkID = parentID
				child.HeadingPath = cloneStrings(parent.HeadingPath)
				out = append(out, child)
				continue
			}

			rem := limitChunks - len(out)
			if rem <= 0 {
				return nil, errChunkBudget
			}
			children, err := chunkSlidingWindow(
				ctx, raw, parent.StartByte, parent.EndByte,
				policy.maxRunes, policy.overlapRunes,
				parent.HeadingPath, parentID, rem,
			)
			if err != nil {
				return nil, err
			}
			out = append(out, children...)
		}
	}
	return out, nil
}

// chunkSlidingWindow deterministically segments raw[rangeStart:rangeEnd] using
// recursive semantic delimiters (paragraph -> line -> sentence -> whitespace -> rune)
// with exact UTF-8 byte offsets and rune-counted overlap.
func chunkSlidingWindow(
	ctx context.Context,
	raw string,
	rangeStart int,
	rangeEnd int,
	maxRunes int,
	overlapRunes int,
	headingPath []string,
	parentChunkID string,
	limitChunks int,
) ([]knowledge.PluginChunk, error) {
	start, end := trimSpaceByteBounds(raw, rangeStart, rangeEnd)
	if start >= end {
		return nil, nil
	}

	var out []knowledge.PluginChunk
	pos := start
	for pos < end {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(out) >= limitChunks {
			return nil, errChunkBudget
		}

		hardEnd := advanceRunes(raw, pos, end, maxRunes)
		chunkEnd := hardEnd
		if hardEnd < end {
			if split := findPreferredSplit(raw, pos, hardEnd, maxRunes); split > pos {
				chunkEnd = split
			}
		}

		cStart, cEnd := trimSpaceByteBounds(raw, pos, chunkEnd)
		if cStart < cEnd {
			out = append(out, knowledge.PluginChunk{
				StartByte:     cStart,
				EndByte:       cEnd,
				Text:          raw[cStart:cEnd],
				HeadingPath:   cloneStrings(headingPath),
				ParentChunkID: parentChunkID,
			})
		}

		if chunkEnd >= end {
			break
		}

		nextPos := chunkEnd
		if overlapRunes > 0 {
			candidate := retreatRunes(raw, pos, chunkEnd, overlapRunes)
			if candidate > pos {
				nextPos = candidate
			}
		}
		// Advance past leading whitespace only when it stays inside (pos, end) and makes strict progress.
		nextTrimmed, _ := trimSpaceByteBounds(raw, nextPos, end)
		if nextTrimmed > pos && nextTrimmed < end {
			nextPos = nextTrimmed
		}
		if nextPos <= pos {
			nextPos = chunkEnd
		}
		pos = nextPos
	}
	return out, nil
}

// findPreferredSplit picks the rightmost semantic break inside raw[start:hardEnd]
// that preserves at least 40% of maxRunes so chunks stay balanced and readable.
func findPreferredSplit(raw string, start, hardEnd, maxRunes int) int {
	minBreak := advanceRunes(raw, start, hardEnd, max(1, maxRunes*2/5))
	window := raw[minBreak:hardEnd]

	// Priority 1: paragraph break
	if idx := strings.LastIndex(window, "\n\n"); idx >= 0 {
		return minBreak + idx + 2
	}
	// Priority 2: line break
	if idx := strings.LastIndexByte(window, '\n'); idx >= 0 {
		return minBreak + idx + 1
	}
	// Priority 3: CJK / Latin sentence terminator
	bestSent := -1
	for _, sep := range []string{"。", "！", "？", "；", ". ", "! ", "? ", "; "} {
		if idx := strings.LastIndex(window, sep); idx >= 0 {
			cand := minBreak + idx + len(sep)
			if cand > bestSent {
				bestSent = cand
			}
		}
	}
	if bestSent > minBreak {
		return bestSent
	}
	// Priority 4: whitespace break
	if idx := strings.LastIndexAny(window, " \t"); idx >= 0 {
		return minBreak + idx + 1
	}
	return hardEnd
}

func advanceRunes(s string, start, limit, count int) int {
	pos := start
	for taken := 0; taken < count && pos < limit; taken++ {
		_, size := utf8.DecodeRuneInString(s[pos:limit])
		if size <= 0 {
			break
		}
		pos += size
	}
	return pos
}

func retreatRunes(s string, floor, end, count int) int {
	pos := end
	for stepped := 0; stepped < count && pos > floor; stepped++ {
		_, size := utf8.DecodeLastRuneInString(s[floor:pos])
		if size <= 0 {
			break
		}
		pos -= size
	}
	return pos
}

func trimSpaceByteBounds(s string, start, end int) (int, int) {
	for start < end {
		r, size := utf8.DecodeRuneInString(s[start:end])
		if !unicode.IsSpace(r) {
			break
		}
		start += size
	}
	for end > start {
		r, size := utf8.DecodeLastRuneInString(s[start:end])
		if !unicode.IsSpace(r) {
			break
		}
		end -= size
	}
	return start, end
}

func validateEmittedChunks(raw string, chunks []knowledge.PluginChunk) error {
	for _, c := range chunks {
		if c.StartByte < 0 || c.EndByte <= c.StartByte || c.EndByte > len(raw) {
			return errChunkBounds
		}
		if !utf8.RuneStart(raw[c.StartByte]) {
			return errChunkBounds
		}
		if c.EndByte < len(raw) && !utf8.RuneStart(raw[c.EndByte]) {
			return errChunkBounds
		}
		if c.Text != "" && c.Text != raw[c.StartByte:c.EndByte] {
			return errChunkBounds
		}
	}
	return nil
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func validID(value string, limit int) bool {
	return value != "" && len(value) <= limit*utf8.UTFMax && utf8.ValidString(value) &&
		utf8.RuneCountInString(value) <= limit && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func validDigest(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
