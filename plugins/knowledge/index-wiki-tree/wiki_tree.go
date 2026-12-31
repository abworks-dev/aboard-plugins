package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

const (
	documentContract   = "aboard.knowledge.source/1"
	maxDocumentBytes   = 64 << 20
	maxTextBytes       = 32 << 20
	maxUnits           = 50000
	maxQueryBytes      = 8192
	maxLimit           = 50
	maxCueOccurrence   = 1000000
	maxLocationOrdinal = 1000000
	maxPageLabelBytes  = 128
	maxTimestampMS     = 1<<53 - 1
	maxSummaryRunes    = 180
)

var (
	errIndexBinding     = errors.New("invalid Knowledge wiki-tree index binding")
	errIndexDocument    = errors.New("invalid Knowledge wiki-tree document")
	errIndexBudget      = errors.New("Knowledge wiki-tree index budget exceeded")
	errRetrievalBinding = errors.New("invalid Knowledge wiki-tree retrieval binding")
	errRetrievalRequest = errors.New("invalid Knowledge wiki-tree retrieval request")
	errRetrievalStale   = errors.New("stale or inconsistent Knowledge wiki-tree artifact")
	errRetrievalBudget  = errors.New("Knowledge wiki-tree retrieval budget exceeded")

	wikiLinkRe     = regexp.MustCompile(`\[\[([^\]|#\r\n]+)(?:#([^\]|\r\n]+))?(?:\|([^\]\r\n]+))?\]\]`)
	markdownRefRe  = regexp.MustCompile(`\[([^\]\r\n]+)\]\(#([A-Za-z0-9_\-\p{Han}]+)\)`)
)

func handle(ctx context.Context, frame knowledge.PluginRequest) (knowledge.PluginResult, error) {
	result := knowledge.PluginResult{
		Version:             frame.Version,
		Operation:           frame.Operation,
		Generation:          frame.Generation,
		PackageDigest:       frame.PackageDigest,
		ConfigurationDigest: frame.ConfigurationDigest,
		Status:              "ok",
	}
	switch frame.Operation {
	case "index":
		if frame.Index == nil || frame.Source != nil || frame.Retrieval != nil || frame.Chunk != nil || frame.Rerank != nil {
			return knowledge.PluginResult{}, knowledge.ErrPluginProtocol
		}
		built, err := buildWikiTreeIndex(ctx, frame)
		if err != nil {
			result.Status, result.Error = "error", err.Error()
			return result, nil
		}
		result.Index = &built
	case "retrieval":
		if frame.Retrieval == nil || frame.Source != nil || frame.Index != nil || frame.Chunk != nil || frame.Rerank != nil {
			return knowledge.PluginResult{}, knowledge.ErrPluginProtocol
		}
		retrieved, err := retrieveWikiTree(ctx, frame)
		if err != nil {
			result.Status, result.Error = "error", err.Error()
			return result, nil
		}
		result.Retrieval = &retrieved
	default:
		return knowledge.PluginResult{}, knowledge.ErrPluginProtocol
	}
	if _, err := knowledge.EncodePluginFrame(result); err != nil {
		result.Index = nil
		result.Retrieval = nil
		result.Status, result.Error = "error", "Knowledge wiki-tree result exceeds the frame budget"
	}
	return result, nil
}

type sourceKey struct {
	id      string
	version int64
}

type unitKey struct {
	sourceID string
	version  int64
	unitID   string
}

type rawSection struct {
	level     int
	title     string
	startByte int
	endByte   int
	startLine int
	endLine   int
	text      string
}

type pendingRef struct {
	fromNodeID string
	target     string
	label      string
}

func buildWikiTreeIndex(ctx context.Context, frame knowledge.PluginRequest) (knowledge.PluginIndexBuildResult, error) {
	in := frame.Index
	generation := in.Generation
	budget := generation.Budget
	if frame.Version != knowledge.PluginProtocolVersion || !validID(frame.Generation, 128) ||
		!validID(generation.ID, 128) || !validDigest(generation.PackageDigest) || !validDigest(generation.ConfigDigest) ||
		frame.PackageDigest != generation.PackageDigest ||
		frame.ConfigurationDigest != generation.ConfigDigest ||
		!knowledge.IsDerivedViewFormat(generation.Format) ||
		generation.State != "building" || len(generation.Sources) == 0 || len(generation.Sources) != len(in.Documents) ||
		budget.MaxBytes < 0 || budget.MaxResults < 0 || budget.Timeout < 0 {
		return knowledge.PluginIndexBuildResult{}, errIndexBinding
	}
	if budget.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(budget.Timeout))
		defer cancel()
	}

	sources := make(map[sourceKey]string, len(generation.Sources))
	for _, src := range generation.Sources {
		key := sourceKey{src.SourceID, src.Version}
		if !validID(src.SourceID, 128) || src.Version < 1 || !validDigest(src.ContentDigest) || sources[key] != "" {
			return knowledge.PluginIndexBuildResult{}, errIndexBinding
		}
		sources[key] = src.ContentDigest
	}

	orderedDocs := slices.Clone(in.Documents)
	slices.SortFunc(orderedDocs, func(a, b knowledge.PluginSourceDocument) int {
		return cmp.Or(cmp.Compare(a.Source.SourceID, b.Source.SourceID), cmp.Compare(a.Source.Version, b.Source.Version))
	})

	limitBytes, limitUnits := int64(maxTextBytes), maxUnits
	if budget.MaxBytes > 0 {
		limitBytes = min(limitBytes, budget.MaxBytes)
	}
	if budget.MaxResults > 0 {
		limitUnits = min(limitUnits, budget.MaxResults)
	}

	var (
		entries     []knowledge.PluginIndexEntry
		nodes       []knowledge.PluginDerivedNode
		edges       []knowledge.PluginDerivedEdge
		outline     []knowledge.PluginDerivedOutlineItem
		pendingRefs []pendingRef
		textBytes   int64
	)

	titleToNodeID := make(map[string]string)
	slugToNodeID := make(map[string]string)
	topTitle := ""
	nodeSeq := 0

	for _, item := range orderedDocs {
		if err := ctx.Err(); err != nil {
			return knowledge.PluginIndexBuildResult{}, err
		}
		key := sourceKey{item.Source.SourceID, item.Source.Version}
		if expected := sources[key]; expected == "" || expected != item.Source.ContentDigest {
			return knowledge.PluginIndexBuildResult{}, errIndexBinding
		}
		delete(sources, key)

		doc := item.Document
		if !validDocument(doc) {
			return knowledge.PluginIndexBuildResult{}, errIndexDocument
		}
		if len(doc.Units) > limitUnits-len(entries) {
			return knowledge.PluginIndexBuildResult{}, errIndexBudget
		}

		seenUnits := make(map[string]bool, len(doc.Units))
		seenCues := make(map[int]bool)

		for _, unit := range doc.Units {
			if !validID(unit.ID, 256) || seenUnits[unit.ID] || !utf8.ValidString(unit.Text) ||
				strings.TrimSpace(unit.Text) == "" || strings.ContainsRune(unit.Text, 0) ||
				!validLocation(doc.Kind, unit.Location) {
				return knowledge.PluginIndexBuildResult{}, errIndexDocument
			}
			seenUnits[unit.ID] = true
			if cue := unit.Location.CueOccurrence; cue != 0 {
				if seenCues[cue] {
					return knowledge.PluginIndexBuildResult{}, errIndexDocument
				}
				seenCues[cue] = true
			}
			textBytes += int64(len(unit.Text))
			if textBytes > limitBytes {
				return knowledge.PluginIndexBuildResult{}, errIndexBudget
			}
			terms, err := tokenizeTerms(ctx, unit.Text)
			if err != nil {
				return knowledge.PluginIndexBuildResult{}, err
			}
			entries = append(entries, knowledge.PluginIndexEntry{
				SourceID: item.Source.SourceID,
				Version:  item.Source.Version,
				UnitID:   unit.ID,
				Start:    0,
				End:      len(unit.Text),
				Text:     unit.Text,
				Terms:    terms,
			})

			sections := extractSections(unit.Text, item.Source.SourceID, unit.ID)
			type stackItem struct {
				level  int
				nodeID string
			}
			var stack []stackItem
			for _, sec := range sections {
				nodeSeq++
				nodeID := fmt.Sprintf("n%d", nodeSeq)
				for len(stack) > 0 && stack[len(stack)-1].level >= sec.level {
					stack = stack[:len(stack)-1]
				}
				parentID := ""
				if len(stack) > 0 {
					parentID = stack[len(stack)-1].nodeID
				}
				stack = append(stack, stackItem{level: sec.level, nodeID: nodeID})

				anchor := knowledge.PluginDerivedAnchor{
					SourceID:  item.Source.SourceID,
					Version:   item.Source.Version,
					UnitID:    unit.ID,
					StartByte: sec.startByte,
					EndByte:   sec.endByte,
					StartLine: sec.startLine,
					EndLine:   sec.endLine,
				}
				kind := "section"
				if sec.level == 1 && parentID == "" {
					kind = "document"
				}
				if topTitle == "" && sec.title != "" {
					topTitle = sec.title
				}

				nodes = append(nodes, knowledge.PluginDerivedNode{
					ID:       nodeID,
					ParentID: parentID,
					Kind:     kind,
					Title:    sec.title,
					Summary:  excerptSummary(sec.text),
					Anchors:  []knowledge.PluginDerivedAnchor{anchor},
				})
				anchorCopy := anchor
				outline = append(outline, knowledge.PluginDerivedOutlineItem{
					NodeID: nodeID,
					Title:  sec.title,
					Depth:  sec.level,
					Anchor: &anchorCopy,
				})
				if parentID != "" {
					edges = append(edges, knowledge.PluginDerivedEdge{
						From:     parentID,
						To:       nodeID,
						Relation: "contains",
					})
				}

				normTitle := strings.ToLower(strings.TrimSpace(sec.title))
				if normTitle != "" {
					if _, exists := titleToNodeID[normTitle]; !exists {
						titleToNodeID[normTitle] = nodeID
					}
					if slug := headingSlug(sec.title); slug != "" {
						if _, exists := slugToNodeID[slug]; !exists {
							slugToNodeID[slug] = nodeID
						}
					}
				}
				for _, ref := range extractCrossRefs(sec.text) {
					pendingRefs = append(pendingRefs, pendingRef{
						fromNodeID: nodeID,
						target:     ref.target,
						label:      ref.label,
					})
				}
			}
		}
	}

	// Resolve cross-reference edges deterministically without duplicates.
	seenEdge := make(map[string]bool, len(edges)+len(pendingRefs))
	for _, e := range edges {
		seenEdge[e.From+"|"+e.To+"|"+e.Relation] = true
	}
	for _, ref := range pendingRefs {
		targetID := resolveRefTarget(ref.target, titleToNodeID, slugToNodeID)
		if targetID == "" || targetID == ref.fromNodeID {
			continue
		}
		ek := ref.fromNodeID + "|" + targetID + "|references"
		if seenEdge[ek] {
			continue
		}
		seenEdge[ek] = true
		edges = append(edges, knowledge.PluginDerivedEdge{
			From:     ref.fromNodeID,
			To:       targetID,
			Relation: "references",
			Label:    ref.label,
		})
	}

	slices.SortFunc(entries, func(a, b knowledge.PluginIndexEntry) int {
		return cmp.Or(cmp.Compare(a.SourceID, b.SourceID), cmp.Compare(a.Version, b.Version), cmp.Compare(a.UnitID, b.UnitID))
	})

	if topTitle == "" {
		topTitle = "Wiki / Tree Derived Projection"
	}
	projection := &knowledge.PluginDerivedProjection{
		Format:  generation.Format,
		Title:   topTitle,
		Summary: fmt.Sprintf("format=%s sources=%d nodes=%d edges=%d", generation.Format, len(generation.Sources), len(nodes), len(edges)),
		Nodes:   nodes,
		Edges:   edges,
		Outline: outline,
	}

	artifact := knowledge.PluginIndexArtifact{
		GenerationID:      generation.ID,
		PackageDigest:     generation.PackageDigest,
		ConfigDigest:      generation.ConfigDigest,
		Format:            generation.Format,
		Entries:           entries,
		DerivedProjection: projection,
	}
	// Canonical SHA-256 covers the full PluginIndexArtifact (including DerivedProjection) with indexDigest empty.
	rawArtifact, err := json.Marshal(artifact)
	if err != nil {
		return knowledge.PluginIndexBuildResult{}, err
	}
	sum := sha256.Sum256(rawArtifact)
	artifact.Digest = hex.EncodeToString(sum[:])

	if err := ctx.Err(); err != nil {
		return knowledge.PluginIndexBuildResult{}, err
	}
	return knowledge.PluginIndexBuildResult{
		GenerationID:      generation.ID,
		Sources:           generation.Sources,
		PackageDigest:     generation.PackageDigest,
		ConfigDigest:      generation.ConfigDigest,
		Format:            generation.Format,
		IndexDigest:       artifact.Digest,
		State:             "ready",
		Summary:           fmt.Sprintf("built %s derived index: sources=%d nodes=%d edges=%d", generation.Format, len(generation.Sources), len(nodes), len(edges)),
		Artifact:          artifact,
		DerivedProjection: projection,
	}, nil
}

func retrieveWikiTree(ctx context.Context, frame knowledge.PluginRequest) (knowledge.PluginRetrievalResult, error) {
	if ctx == nil {
		return knowledge.PluginRetrievalResult{}, errRetrievalRequest
	}
	in := frame.Retrieval
	if frame.Version != knowledge.PluginProtocolVersion || !validID(frame.Generation, 128) ||
		!validDigest(frame.PackageDigest) || !validDigest(frame.ConfigurationDigest) {
		return knowledge.PluginRetrievalResult{}, errRetrievalBinding
	}
	trimmedQuery := strings.TrimSpace(in.Query)
	if !validID(in.WorkspaceID, 128) || !validID(in.PrincipalID, 128) ||
		in.Limit < 1 || in.Limit > maxLimit ||
		!validDigest(in.PackageDigest) || !validDigest(in.ConfigDigest) ||
		in.Budget.MaxBytes < 0 || in.Budget.MaxResults < 0 || in.Budget.Timeout < 0 ||
		len(in.Allowed) == 0 || !utf8.ValidString(in.Query) || strings.ContainsRune(in.Query, 0) ||
		trimmedQuery == "" || len(in.Query) > maxQueryBytes {
		return knowledge.PluginRetrievalResult{}, errRetrievalRequest
	}
	if in.Budget.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(in.Budget.Timeout))
		defer cancel()
	}

	gen := in.Generation
	if !validID(gen.ID, 128) || gen.State != "published" ||
		!knowledge.IsDerivedViewFormat(gen.Format) ||
		!validDigest(gen.PackageDigest) || !validDigest(gen.ConfigDigest) ||
		gen.PackageDigest != in.PackageDigest || gen.ConfigDigest != in.ConfigDigest ||
		gen.Budget.MaxBytes < 0 || gen.Budget.MaxResults < 0 || gen.Budget.Timeout < 0 ||
		len(gen.Sources) == 0 {
		return knowledge.PluginRetrievalResult{}, errRetrievalBinding
	}

	genSources := make(map[sourceKey]string, len(gen.Sources))
	for _, src := range gen.Sources {
		key := sourceKey{src.SourceID, src.Version}
		if !validID(src.SourceID, 128) || src.Version < 1 || !validDigest(src.ContentDigest) || genSources[key] != "" {
			return knowledge.PluginRetrievalResult{}, errRetrievalBinding
		}
		genSources[key] = src.ContentDigest
	}

	allowed := make(map[sourceKey]string, len(in.Allowed))
	for _, item := range in.Allowed {
		key := sourceKey{item.SourceID, item.Version}
		if !validID(item.SourceID, 128) || item.Version < 1 || !validDigest(item.ContentDigest) || allowed[key] != "" {
			return knowledge.PluginRetrievalResult{}, errRetrievalRequest
		}
		allowed[key] = item.ContentDigest
	}

	if err := validateArtifact(in.Index, in); err != nil {
		return knowledge.PluginRetrievalResult{}, err
	}

	terms, err := tokenizeTerms(ctx, in.Query)
	if err != nil {
		return knowledge.PluginRetrievalResult{}, err
	}
	if len(terms) == 0 {
		return knowledge.PluginRetrievalResult{}, errRetrievalRequest
	}
	wanted := make(map[string]bool, len(terms))
	for _, term := range terms {
		wanted[term] = true
	}

	// Build unit -> derived nodes index and inbound cross-reference counts for outline-aware ranking.
	nodesByUnit := make(map[unitKey][]knowledge.PluginDerivedNode)
	inDegree := make(map[string]int)
	if proj := in.Index.DerivedProjection; proj != nil {
		for _, e := range proj.Edges {
			if e.Relation == "references" {
				inDegree[e.To]++
			}
		}
		for _, node := range proj.Nodes {
			for _, a := range node.Anchors {
				uk := unitKey{a.SourceID, a.Version, a.UnitID}
				nodesByUnit[uk] = append(nodesByUnit[uk], node)
			}
		}
	}

	limitBytes := int64(maxTextBytes)
	if in.Budget.MaxBytes > 0 {
		limitBytes = min(limitBytes, in.Budget.MaxBytes)
	}

	var scannedBytes int64
	candidates := make([]knowledge.PluginRetrievalCandidate, 0)
	for _, entry := range in.Index.Entries {
		if err := ctx.Err(); err != nil {
			return knowledge.PluginRetrievalResult{}, err
		}
		sKey := sourceKey{entry.SourceID, entry.Version}
		allowedDigest, ok := allowed[sKey]
		if !ok {
			continue
		}
		genDigest, inGen := genSources[sKey]
		if !inGen || genDigest != allowedDigest || !validID(entry.UnitID, 256) ||
			!utf8.ValidString(entry.Text) || strings.ContainsRune(entry.Text, 0) ||
			entry.Start < 0 || entry.End <= entry.Start || entry.End > len(entry.Text) {
			return knowledge.PluginRetrievalResult{}, errRetrievalStale
		}
		scannedBytes += int64(len(entry.Text))
		if scannedBytes > limitBytes {
			return knowledge.PluginRetrievalResult{}, errRetrievalBudget
		}

		unitNodes := nodesByUnit[unitKey{entry.SourceID, entry.Version, entry.UnitID}]
		if len(unitNodes) > 0 {
			for _, node := range unitNodes {
				for _, anchor := range node.Anchors {
					if anchor.SourceID != entry.SourceID || anchor.Version != entry.Version || anchor.UnitID != entry.UnitID {
						continue
					}
					if anchor.StartByte < entry.Start || anchor.EndByte <= anchor.StartByte || anchor.EndByte > entry.End {
						return knowledge.PluginRetrievalResult{}, errRetrievalStale
					}
					sectionText := entry.Text[anchor.StartByte:anchor.EndByte]
					secTerms, err := tokenizeTerms(ctx, sectionText)
					if err != nil {
						return knowledge.PluginRetrievalResult{}, err
					}
					matched := countMatchedTerms(secTerms, wanted)
					if matched == 0 {
						continue
					}
					relStart, relEnd := matchSpan(sectionText, trimmedQuery, wanted)
					if relStart < 0 || relEnd <= relStart || relEnd > len(sectionText) {
						relStart, relEnd = 0, len(sectionText)
					}
					absStart := anchor.StartByte + relStart
					absEnd := anchor.StartByte + relEnd
					if absStart < entry.Start || absEnd <= absStart || absEnd > entry.End {
						continue
					}
					score := float64(matched) / float64(len(wanted))
					titleLower := strings.ToLower(node.Title)
					if strings.Contains(titleLower, strings.ToLower(trimmedQuery)) {
						score += 0.25
					}
					if deg := inDegree[node.ID]; deg > 0 {
						score += min(0.15, float64(deg)*0.05)
					}
					candidates = append(candidates, knowledge.PluginRetrievalCandidate{
						GenerationID:  gen.ID,
						PackageDigest: in.PackageDigest,
						ConfigDigest:  in.ConfigDigest,
						SourceID:      entry.SourceID,
						Version:       entry.Version,
						UnitID:        entry.UnitID,
						Start:         absStart,
						End:           absEnd,
						Text:          entry.Text[absStart:absEnd],
						Score:         score,
						Summary:       fmt.Sprintf("node=%s title=%s source=%s version=%d", node.ID, node.Title, entry.SourceID, entry.Version),
					})
				}
			}
			continue
		}

		// Fallback to unit-level matching if no anchor mapped to this unit.
		matched := countMatchedTerms(entry.Terms, wanted)
		if matched == 0 {
			continue
		}
		start, end := matchSpan(entry.Text, trimmedQuery, wanted)
		if start < entry.Start || end <= start || end > entry.End {
			continue
		}
		candidates = append(candidates, knowledge.PluginRetrievalCandidate{
			GenerationID:  gen.ID,
			PackageDigest: in.PackageDigest,
			ConfigDigest:  in.ConfigDigest,
			SourceID:      entry.SourceID,
			Version:       entry.Version,
			UnitID:        entry.UnitID,
			Start:         start,
			End:           end,
			Text:          entry.Text[start:end],
			Score:         float64(matched) / float64(len(wanted)),
			Summary:       fmt.Sprintf("source=%s version=%d unit=%s", entry.SourceID, entry.Version, entry.UnitID),
		})
	}

	slices.SortStableFunc(candidates, func(a, b knowledge.PluginRetrievalCandidate) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.SourceID, b.SourceID), cmp.Compare(a.Version, b.Version), cmp.Compare(a.UnitID, b.UnitID), cmp.Compare(a.Start, b.Start))
	})
	limit := in.Limit
	if in.Budget.MaxResults > 0 && in.Budget.MaxResults < limit {
		limit = in.Budget.MaxResults
	}
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	if err := ctx.Err(); err != nil {
		return knowledge.PluginRetrievalResult{}, err
	}
	return knowledge.PluginRetrievalResult{
		GenerationID: gen.ID,
		Candidates:   candidates,
		Summary:      fmt.Sprintf("retrieved derived=%s generation=%s candidates=%d", gen.Format, gen.ID, len(candidates)),
	}, nil
}

func extractSections(text, sourceID, unitID string) []rawSection {
	var sections []rawSection
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0

	curLevel := 1
	curTitle := ""
	curStart := 0
	curStartLine := 1
	lineNum := 0
	offset := 0

	flush := func(endByte, endLine int) {
		s, e := trimSpaceByteBounds(text, curStart, endByte)
		if s >= e {
			return
		}
		title := curTitle
		if title == "" {
			title = fmt.Sprintf("%s (%s)", sourceID, unitID)
		}
		if endLine < curStartLine {
			endLine = curStartLine
		}
		sections = append(sections, rawSection{
			level:     curLevel,
			title:     title,
			startByte: s,
			endByte:   e,
			startLine: curStartLine,
			endLine:   endLine,
			text:      text[s:e],
		})
	}

	for offset < len(text) {
		lineNum++
		lineStart := offset
		nl := strings.IndexByte(text[offset:], '\n')
		var lineEnd int
		if nl < 0 {
			lineEnd = len(text)
			offset = len(text)
		} else {
			lineEnd = offset + nl
			offset = lineEnd + 1
		}
		line := strings.TrimSuffix(text[lineStart:lineEnd], "\r")
		trimmed := strings.TrimLeft(line, " \t")

		if ch, count := detectFence(trimmed); count >= 3 {
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLen = count
			} else if ch == fenceChar && count >= fenceLen && strings.TrimSpace(trimmed[count:]) == "" {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}
		if inFence {
			continue
		}
		if level, title, ok := parseATXHeading(trimmed); ok {
			if lineStart > curStart {
				flush(lineStart, lineNum-1)
			}
			curLevel = level
			curTitle = title
			curStart = lineStart
			curStartLine = lineNum
		}
	}
	flush(len(text), max(1, lineNum))
	return sections
}

type parsedRef struct {
	target string
	label  string
}

func extractCrossRefs(text string) []parsedRef {
	var refs []parsedRef
	for _, m := range wikiLinkRe.FindAllStringSubmatch(text, -1) {
		target := strings.TrimSpace(m[1])
		if sub := strings.TrimSpace(m[2]); sub != "" {
			target = sub
		}
		label := strings.TrimSpace(m[3])
		if label == "" {
			label = target
		}
		if target != "" {
			refs = append(refs, parsedRef{target: target, label: label})
		}
	}
	for _, m := range markdownRefRe.FindAllStringSubmatch(text, -1) {
		label := strings.TrimSpace(m[1])
		anchor := strings.TrimSpace(m[2])
		if anchor != "" {
			refs = append(refs, parsedRef{target: anchor, label: label})
		}
	}
	return refs
}

func resolveRefTarget(target string, titleToID, slugToID map[string]string) string {
	norm := strings.ToLower(strings.TrimSpace(target))
	if id, ok := titleToID[norm]; ok {
		return id
	}
	if id, ok := slugToID[norm]; ok {
		return id
	}
	if slug := headingSlug(target); slug != "" {
		if id, ok := slugToID[slug]; ok {
			return id
		}
	}
	return ""
}

func headingSlug(title string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Han, r):
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == '_' || unicode.IsSpace(r):
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

func excerptSummary(text string) string {
	flat := strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(flat) <= maxSummaryRunes {
		return flat
	}
	pos := 0
	for count := 0; count < maxSummaryRunes && pos < len(flat); count++ {
		_, size := utf8.DecodeRuneInString(flat[pos:])
		pos += size
	}
	return strings.TrimSpace(flat[:pos]) + "..."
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
	if level == 0 || level >= len(trimmed) || (trimmed[level] != ' ' && trimmed[level] != '\t') {
		return 0, "", false
	}
	title := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(trimmed[level:]), "#"))
	if title == "" {
		return 0, "", false
	}
	return level, title, true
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

func validateArtifact(artifact knowledge.PluginIndexArtifact, in *knowledge.PluginRetrievalRequest) error {
	if artifact.GenerationID != in.Generation.ID || artifact.PackageDigest != in.PackageDigest ||
		artifact.ConfigDigest != in.ConfigDigest || artifact.Format != in.Generation.Format ||
		!validDigest(artifact.Digest) || artifact.DerivedProjection == nil ||
		artifact.DerivedProjection.Format != in.Generation.Format {
		return errRetrievalStale
	}
	canonical := artifact
	canonical.Digest = ""
	raw, err := json.Marshal(canonical)
	if err != nil {
		return errRetrievalStale
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != artifact.Digest {
		return errRetrievalStale
	}
	return nil
}

func countMatchedTerms(terms []string, wanted map[string]bool) int {
	matched := 0
	seen := make(map[string]bool, len(wanted))
	for _, term := range terms {
		if wanted[term] && !seen[term] {
			matched++
			seen[term] = true
		}
	}
	return matched
}

func tokenizeTerms(ctx context.Context, text string) ([]string, error) {
	var terms []string
	start := -1
	flush := func(end int) {
		if start >= 0 {
			terms = append(terms, strings.ToLower(text[start:end]))
			start = -1
		}
	}
	for offset, r := range text {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch {
		case unicode.Is(unicode.Han, r):
			flush(offset)
			terms = append(terms, string(r))
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			if start < 0 {
				start = offset
			}
		default:
			flush(offset)
		}
	}
	flush(len(text))
	return terms, nil
}

func matchSpan(text, query string, wanted map[string]bool) (int, int) {
	if query != "" {
		if start, end := matchPhraseSpan(text, query); start >= 0 && end > start {
			return start, end
		}
	}
	start := -1
	for offset, r := range text {
		switch {
		case unicode.Is(unicode.Han, r):
			if start >= 0 {
				if wanted[strings.ToLower(text[start:offset])] {
					return start, offset
				}
				start = -1
			}
			if wanted[string(r)] {
				end := offset + utf8.RuneLen(r)
				for end < len(text) {
					nextRune, size := utf8.DecodeRuneInString(text[end:])
					if !unicode.Is(unicode.Han, nextRune) || !wanted[string(nextRune)] {
						break
					}
					end += size
				}
				return offset, end
			}
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			if start < 0 {
				start = offset
			}
		default:
			if start >= 0 {
				if wanted[strings.ToLower(text[start:offset])] {
					return start, offset
				}
				start = -1
			}
		}
	}
	if start >= 0 && wanted[strings.ToLower(text[start:])] {
		return start, len(text)
	}
	return -1, -1
}

func matchPhraseSpan(text, query string) (int, int) {
	if idx := strings.Index(text, query); idx >= 0 {
		return idx, idx + len(query)
	}
	qRunes := []rune(query)
	if len(qRunes) == 0 {
		return -1, -1
	}
	for i := range qRunes {
		qRunes[i] = unicode.ToLower(qRunes[i])
	}
	for offset := range text {
		pos := offset
		matched := true
		for _, qr := range qRunes {
			if pos >= len(text) {
				matched = false
				break
			}
			tr, size := utf8.DecodeRuneInString(text[pos:])
			if unicode.ToLower(tr) != qr {
				matched = false
				break
			}
			pos += size
		}
		if matched {
			return offset, pos
		}
	}
	return -1, -1
}

func validDocument(doc knowledge.PluginDocument) bool {
	switch doc.Kind {
	case "existing", "srt", "vtt", "txt", "xlsx", "pdf-text":
	default:
		return false
	}
	return doc.Contract == documentContract &&
		validDigest(doc.InputSHA256) && 0 < doc.InputBytes && doc.InputBytes <= maxDocumentBytes &&
		validID(doc.Adapter, 256) && len(doc.Units) > 0
}

func validLocation(kind string, location knowledge.PluginLocation) bool {
	switch kind {
	case "existing":
		return location == (knowledge.PluginLocation{Kind: "existing-text"})
	case "srt", "vtt":
		return location.Kind == "subtitle-cue" && location.PageOrdinal == 0 && location.PageLabel == "" &&
			location.Sheet == "" && location.Range == "" && location.Row == 0 &&
			location.CueOccurrence > 0 && location.CueOccurrence <= maxCueOccurrence &&
			(location.CueID == "" || validID(location.CueID, 256)) &&
			location.StartMS >= 0 && location.EndMS > location.StartMS && location.EndMS <= maxTimestampMS
	case "txt":
		return location.Kind == "text-lines" && location.PageOrdinal == 0 && location.PageLabel == "" &&
			location.Sheet == "" && validID(location.Range, 64) &&
			location.Row >= 1 && location.Row <= maxLocationOrdinal &&
			location.CueOccurrence == 0 && location.CueID == "" && location.StartMS == 0 && location.EndMS == 0
	case "xlsx":
		return location.Kind == "xlsx-row" && location.PageOrdinal == 0 && location.PageLabel == "" &&
			validID(location.Sheet, 128) && validID(location.Range, 64) &&
			location.Row >= 1 && location.Row <= maxLocationOrdinal &&
			location.CueOccurrence == 0 && location.CueID == "" && location.StartMS == 0 && location.EndMS == 0
	case "pdf-text":
		return location.Kind == "pdf-page" && location.PageOrdinal >= 1 && location.PageOrdinal <= maxLocationOrdinal &&
			validPageLabel(location.PageLabel) &&
			location.Sheet == "" && location.Range == "" && location.Row == 0 &&
			location.CueOccurrence == 0 && location.CueID == "" && location.StartMS == 0 && location.EndMS == 0
	default:
		return false
	}
}

func validPageLabel(value string) bool {
	if value == "" {
		return true
	}
	return len(value) <= maxPageLabelBytes && utf8.ValidString(value) &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func validID(value string, limit int) bool {
	return value != "" && len(value) <= limit*utf8.UTFMax && utf8.ValidString(value) &&
		utf8.RuneCountInString(value) <= limit && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, unicode.IsControl) < 0 && !strings.ContainsAny(value, "\\/")
}

func validDigest(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
