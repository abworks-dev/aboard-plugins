package attachmentpdf

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	maxInputBytes    = 16 << 20
	maxPages         = 1000
	maxPageTextBytes = 2 << 20
	maxTotalText     = 32 << 20
	maxStreamBytes   = 64 << 20
	maxPageLabelSize = 128
	maxXRefChain     = 16
	maxObjDepth      = 64
	maxXObjectDepth  = 8
	maxXRefEntries   = 250000
)

var (
	ErrInvalidPDF     = errors.New("invalid PDF document")
	ErrEncryptedPDF   = errors.New("encrypted PDF is not supported")
	ErrUnsafePDF      = errors.New("PDF contains embedded script or active action")
	ErrUnsupportedPDF = errors.New("unsupported PDF stream filter or font encoding")
	ErrNoTextLayer    = errors.New("PDF page text layer unavailable")
	ErrInvalidBudget  = errors.New("invalid PDF parse budget")
	ErrBudgetExceeded = errors.New("PDF parse budget exceeded")
)

type Budget struct {
	MaxBytes int
	MaxPages int
}

type Document struct {
	InputSHA256 string
	InputBytes  int
	Units       []Unit
}

type PageLocation struct {
	PageOrdinal int
	PageLabel   string
}

type Unit struct {
	ID       string
	Text     string
	Location PageLocation
}

// ParsePDF extracts plain text and ISO 32000-1 PageLabels from unencrypted PDF
// documents using only the Go standard library. It fails closed on encryption,
// embedded JavaScript/OpenAction/Launch/AA objects, image-only pages without
// text layers, invalid display labels, unsupported stream filters, and
// Type0/CIDFonts lacking a ToUnicode CMap.
func ParsePDF(ctx context.Context, raw []byte, budget Budget) (Document, error) {
	if ctx == nil {
		return Document{}, ErrInvalidPDF
	}
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	if budget.MaxBytes < 1 || budget.MaxPages < 1 {
		return Document{}, ErrInvalidBudget
	}
	if len(raw) == 0 {
		return Document{}, ErrInvalidPDF
	}
	if len(raw) > min(budget.MaxBytes, maxInputBytes) {
		return Document{}, ErrBudgetExceeded
	}
	if !bytes.HasPrefix(raw, []byte("%PDF-1.")) && !bytes.HasPrefix(raw, []byte("%PDF-2.")) {
		return Document{}, ErrInvalidPDF
	}

	doc, err := openPDF(ctx, raw)
	if err != nil {
		return Document{}, err
	}
	if _, encrypted := doc.trailer["Encrypt"]; encrypted {
		return Document{}, ErrEncryptedPDF
	}
	rootObj, err := doc.resolve(doc.trailer["Root"], 0)
	if err != nil {
		return Document{}, err
	}
	rootDict, ok := rootObj.(pdfDict)
	if !ok {
		return Document{}, ErrInvalidPDF
	}
	if err := doc.rejectUnsafeObjects(ctx, rootDict); err != nil {
		return Document{}, err
	}
	pagesObj, err := doc.resolve(rootDict["Pages"], 0)
	if err != nil {
		return Document{}, err
	}
	pagesDict, ok := pagesObj.(pdfDict)
	if !ok {
		return Document{}, ErrInvalidPDF
	}

	pageLimit := min(budget.MaxPages, maxPages)
	var pages []pageNode
	visited := make(map[int]bool)
	if err := doc.collectPages(ctx, pagesDict, nil, visited, 0, pageLimit, &pages); err != nil {
		return Document{}, err
	}
	if len(pages) == 0 {
		return Document{}, ErrInvalidPDF
	}

	labels, err := doc.pageLabels(ctx, rootDict, len(pages))
	if err != nil {
		return Document{}, err
	}
	for _, label := range labels {
		if !utf8.ValidString(label) || strings.ContainsRune(label, 0) || len(label) > maxPageLabelSize {
			return Document{}, fmt.Errorf("%w: invalid page display label", ErrInvalidPDF)
		}
	}

	units := make([]Unit, 0, len(pages))
	totalBytes := 0
	for i, page := range pages {
		if err := ctx.Err(); err != nil {
			return Document{}, err
		}
		text, err := doc.extractPageText(ctx, page)
		if err != nil {
			return Document{}, err
		}
		if strings.TrimSpace(text) == "" {
			return Document{}, fmt.Errorf("%w: page %d", ErrNoTextLayer, i+1)
		}
		if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			return Document{}, ErrInvalidPDF
		}
		if len(text) > maxPageTextBytes {
			return Document{}, ErrBudgetExceeded
		}
		totalBytes += len(text)
		if totalBytes > maxTotalText {
			return Document{}, ErrBudgetExceeded
		}
		units = append(units, Unit{
			ID:       fmt.Sprintf("page-%d", i+1),
			Text:     text,
			Location: PageLocation{PageOrdinal: i + 1, PageLabel: labels[i]},
		})
	}
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	sum := sha256.Sum256(raw)
	return Document{
		InputSHA256: hex.EncodeToString(sum[:]),
		InputBytes:  len(raw),
		Units:       units,
	}, nil
}

// --- PDF data model & object resolution ---

type pdfName string
type pdfString struct {
	raw []byte
	hex bool
}
type pdfArray []any
type pdfDict map[string]any
type pdfRef struct {
	num int
	gen int
}
type pdfStream struct {
	dict pdfDict
	data []byte
}

type xrefEntry struct {
	kind   int // 0=free, 1=uncompressed offset, 2=compressed in objstm
	offset int64
	index  int
}

type pdfReader struct {
	raw        []byte
	xref       map[int]xrefEntry
	trailer    pdfDict
	objCache   map[int]any
	objStmData map[int]map[int]any
}

type pageNode struct {
	dict      pdfDict
	resources pdfDict
}

func openPDF(ctx context.Context, raw []byte) (*pdfReader, error) {
	tailStart := max(0, len(raw)-4096)
	tail := raw[tailStart:]
	idx := bytes.LastIndex(tail, []byte("startxref"))
	if idx < 0 {
		return nil, ErrInvalidPDF
	}
	l := newLexer(tail[idx+len("startxref"):])
	tok, err := l.nextToken()
	if err != nil {
		return nil, ErrInvalidPDF
	}
	offset, err := strconv.ParseInt(tok, 10, 64)
	if err != nil || offset < 0 || offset >= int64(len(raw)) {
		return nil, ErrInvalidPDF
	}

	pr := &pdfReader{
		raw:        raw,
		xref:       make(map[int]xrefEntry),
		objCache:   make(map[int]any),
		objStmData: make(map[int]map[int]any),
	}
	seenOffsets := make(map[int64]bool)
	cur := offset
	for chain := 0; chain < maxXRefChain; chain++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if seenOffsets[cur] || cur < 0 || cur >= int64(len(raw)) {
			return nil, ErrInvalidPDF
		}
		seenOffsets[cur] = true
		trailer, err := pr.parseXRefAt(cur)
		if err != nil {
			return nil, err
		}
		if pr.trailer == nil {
			pr.trailer = trailer
		}
		prevVal, hasPrev := trailer["Prev"]
		if !hasPrev {
			break
		}
		prevInt, ok := asInt(prevVal)
		if !ok {
			return nil, ErrInvalidPDF
		}
		cur = prevInt
		if chain == maxXRefChain-1 {
			return nil, ErrInvalidPDF
		}
	}
	if pr.trailer == nil {
		return nil, ErrInvalidPDF
	}
	return pr, nil
}

func (pr *pdfReader) parseXRefAt(offset int64) (pdfDict, error) {
	l := newLexer(pr.raw[offset:])
	l.skipWS()
	if bytes.HasPrefix(l.rest(), []byte("xref")) {
		l.pos += 4
		for {
			l.skipWS()
			if bytes.HasPrefix(l.rest(), []byte("trailer")) {
				l.pos += len("trailer")
				obj, err := l.parseObject(0)
				if err != nil {
					return nil, ErrInvalidPDF
				}
				dict, ok := obj.(pdfDict)
				if !ok {
					return nil, ErrInvalidPDF
				}
				return dict, nil
			}
			startTok, err := l.nextToken()
			if err != nil {
				return nil, ErrInvalidPDF
			}
			countTok, err := l.nextToken()
			if err != nil {
				return nil, ErrInvalidPDF
			}
			startNum, err1 := strconv.Atoi(startTok)
			count, err2 := strconv.Atoi(countTok)
			if err1 != nil || err2 != nil || startNum < 0 || count < 0 || len(pr.xref)+count > maxXRefEntries {
				return nil, ErrInvalidPDF
			}
			for i := 0; i < count; i++ {
				offTok, e1 := l.nextToken()
				genTok, e2 := l.nextToken()
				flagTok, e3 := l.nextToken()
				if e1 != nil || e2 != nil || e3 != nil {
					return nil, ErrInvalidPDF
				}
				offVal, e4 := strconv.ParseInt(offTok, 10, 64)
				_, e5 := strconv.Atoi(genTok)
				if e4 != nil || e5 != nil || (flagTok != "n" && flagTok != "f") {
					return nil, ErrInvalidPDF
				}
				objNum := startNum + i
				if _, exists := pr.xref[objNum]; !exists {
					if flagTok == "n" {
						pr.xref[objNum] = xrefEntry{kind: 1, offset: offVal}
					} else {
						pr.xref[objNum] = xrefEntry{kind: 0}
					}
				}
			}
		}
	}

	// PDF 1.5+ cross-reference stream
	_, _, obj, err := pr.parseIndirectObjectAt(offset)
	if err != nil {
		return nil, err
	}
	st, ok := obj.(pdfStream)
	if !ok {
		return nil, ErrInvalidPDF
	}
	typ, _ := st.dict["Type"].(pdfName)
	if typ != "XRef" {
		return nil, ErrInvalidPDF
	}
	decoded, err := decodeStream(st)
	if err != nil {
		return nil, err
	}
	wArr, ok := st.dict["W"].(pdfArray)
	if !ok || len(wArr) != 3 {
		return nil, ErrInvalidPDF
	}
	var w [3]int
	for i := 0; i < 3; i++ {
		v, ok := asInt(wArr[i])
		if !ok || v < 0 || v > 8 {
			return nil, ErrInvalidPDF
		}
		w[i] = int(v)
	}
	rowSize := w[0] + w[1] + w[2]
	if rowSize <= 0 {
		return nil, ErrInvalidPDF
	}
	sizeVal, ok := asInt(st.dict["Size"])
	if !ok || sizeVal < 0 {
		return nil, ErrInvalidPDF
	}
	var sections []int64
	if idxArr, hasIdx := st.dict["Index"].(pdfArray); hasIdx {
		if len(idxArr)%2 != 0 {
			return nil, ErrInvalidPDF
		}
		for _, item := range idxArr {
			v, ok := asInt(item)
			if !ok || v < 0 {
				return nil, ErrInvalidPDF
			}
			sections = append(sections, v)
		}
	} else {
		sections = []int64{0, sizeVal}
	}
	pos := 0
	for s := 0; s < len(sections); s += 2 {
		first := int(sections[s])
		count := int(sections[s+1])
		if len(pr.xref)+count > maxXRefEntries {
			return nil, ErrInvalidPDF
		}
		for i := 0; i < count; i++ {
			if pos+rowSize > len(decoded) {
				return nil, ErrInvalidPDF
			}
			f1 := uint64(1)
			if w[0] > 0 {
				f1 = readBEUint(decoded[pos : pos+w[0]])
			}
			f2 := readBEUint(decoded[pos+w[0] : pos+w[0]+w[1]])
			f3 := readBEUint(decoded[pos+w[0]+w[1] : pos+rowSize])
			pos += rowSize
			objNum := first + i
			if _, exists := pr.xref[objNum]; !exists {
				switch f1 {
				case 0:
					pr.xref[objNum] = xrefEntry{kind: 0}
				case 1:
					pr.xref[objNum] = xrefEntry{kind: 1, offset: int64(f2)}
				case 2:
					pr.xref[objNum] = xrefEntry{kind: 2, offset: int64(f2), index: int(f3)}
				}
			}
		}
	}
	return st.dict, nil
}

func readBEUint(b []byte) uint64 {
	var v uint64
	for _, x := range b {
		v = (v << 8) | uint64(x)
	}
	return v
}

func (pr *pdfReader) parseIndirectObjectAt(offset int64) (int, int, any, error) {
	if offset < 0 || offset >= int64(len(pr.raw)) {
		return 0, 0, nil, ErrInvalidPDF
	}
	l := newLexer(pr.raw[offset:])
	numTok, err := l.nextToken()
	if err != nil {
		return 0, 0, nil, ErrInvalidPDF
	}
	genTok, err := l.nextToken()
	if err != nil {
		return 0, 0, nil, ErrInvalidPDF
	}
	objTok, err := l.nextToken()
	if err != nil || objTok != "obj" {
		return 0, 0, nil, ErrInvalidPDF
	}
	num, e1 := strconv.Atoi(numTok)
	gen, e2 := strconv.Atoi(genTok)
	if e1 != nil || e2 != nil {
		return 0, 0, nil, ErrInvalidPDF
	}
	val, err := l.parseObject(0)
	if err != nil {
		return 0, 0, nil, err
	}
	l.skipWS()
	if dict, isDict := val.(pdfDict); isDict && bytes.HasPrefix(l.rest(), []byte("stream")) {
		l.pos += len("stream")
		if l.pos < len(l.data) && l.data[l.pos] == '\r' {
			l.pos++
		}
		if l.pos < len(l.data) && l.data[l.pos] == '\n' {
			l.pos++
		} else {
			return 0, 0, nil, ErrInvalidPDF
		}
		lengthObj, err := pr.resolve(dict["Length"], 1)
		if err != nil {
			return 0, 0, nil, err
		}
		length, ok := asInt(lengthObj)
		if !ok || length < 0 || int64(l.pos)+length > int64(len(l.data)) {
			return 0, 0, nil, ErrInvalidPDF
		}
		streamBytes := l.data[l.pos : l.pos+int(length)]
		return num, gen, pdfStream{dict: dict, data: streamBytes}, nil
	}
	return num, gen, val, nil
}

func (pr *pdfReader) resolve(v any, depth int) (any, error) {
	if depth > maxObjDepth {
		return nil, ErrInvalidPDF
	}
	ref, ok := v.(pdfRef)
	if !ok {
		return v, nil
	}
	if cached, found := pr.objCache[ref.num]; found {
		return cached, nil
	}
	entry, exists := pr.xref[ref.num]
	if !exists || entry.kind == 0 {
		return nil, nil
	}
	var obj any
	var err error
	if entry.kind == 1 {
		_, _, obj, err = pr.parseIndirectObjectAt(entry.offset)
		if err != nil {
			return nil, err
		}
	} else if entry.kind == 2 {
		obj, err = pr.loadFromObjStm(int(entry.offset), ref.num, depth+1)
		if err != nil {
			return nil, err
		}
	} else {
		return nil, ErrInvalidPDF
	}
	pr.objCache[ref.num] = obj
	return pr.resolve(obj, depth+1)
}

func (pr *pdfReader) loadFromObjStm(stmNum, targetNum, depth int) (any, error) {
	if parsed, ok := pr.objStmData[stmNum]; ok {
		return parsed[targetNum], nil
	}
	obj, err := pr.resolve(pdfRef{num: stmNum, gen: 0}, depth+1)
	if err != nil {
		return nil, err
	}
	st, ok := obj.(pdfStream)
	if !ok {
		return nil, ErrInvalidPDF
	}
	nVal, ok1 := asInt(st.dict["N"])
	firstVal, ok2 := asInt(st.dict["First"])
	if !ok1 || !ok2 || nVal < 0 || nVal > maxXRefEntries || firstVal < 0 {
		return nil, ErrInvalidPDF
	}
	decoded, err := decodeStream(st)
	if err != nil {
		return nil, err
	}
	if int(firstVal) > len(decoded) {
		return nil, ErrInvalidPDF
	}
	header := newLexer(decoded[:firstVal])
	type pair struct{ num, off int }
	pairs := make([]pair, 0, nVal)
	for i := int64(0); i < nVal; i++ {
		t1, e1 := header.nextToken()
		t2, e2 := header.nextToken()
		if e1 != nil || e2 != nil {
			return nil, ErrInvalidPDF
		}
		n, e3 := strconv.Atoi(t1)
		o, e4 := strconv.Atoi(t2)
		if e3 != nil || e4 != nil || o < 0 {
			return nil, ErrInvalidPDF
		}
		pairs = append(pairs, pair{n, o})
	}
	parsed := make(map[int]any, len(pairs))
	body := decoded[firstVal:]
	for _, p := range pairs {
		if p.off >= len(body) {
			return nil, ErrInvalidPDF
		}
		ol := newLexer(body[p.off:])
		val, err := ol.parseObject(0)
		if err != nil {
			return nil, ErrInvalidPDF
		}
		parsed[p.num] = val
	}
	pr.objStmData[stmNum] = parsed
	return parsed[targetNum], nil
}

// --- Active script / launch action rejection ---

func (pr *pdfReader) rejectUnsafeObjects(ctx context.Context, rootDict pdfDict) error {
	visitedRefs := make(map[int]bool, len(pr.xref))
	if err := pr.scanUnsafeValue(ctx, pr.trailer, visitedRefs, 0); err != nil {
		return err
	}
	if err := pr.scanUnsafeValue(ctx, rootDict, visitedRefs, 0); err != nil {
		return err
	}
	objNums := make([]int, 0, len(pr.xref))
	for num, entry := range pr.xref {
		if entry.kind == 1 || entry.kind == 2 {
			objNums = append(objNums, num)
		}
	}
	sort.Ints(objNums)
	for _, num := range objNums {
		if err := ctx.Err(); err != nil {
			return err
		}
		if visitedRefs[num] {
			continue
		}
		if err := pr.scanUnsafeValue(ctx, pdfRef{num: num, gen: 0}, visitedRefs, 0); err != nil {
			return err
		}
	}
	return nil
}

func (pr *pdfReader) scanUnsafeValue(ctx context.Context, v any, visitedRefs map[int]bool, depth int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > maxObjDepth {
		return ErrInvalidPDF
	}
	switch x := v.(type) {
	case pdfRef:
		if visitedRefs[x.num] {
			return nil
		}
		visitedRefs[x.num] = true
		resolved, err := pr.resolve(x, 0)
		if err != nil {
			return err
		}
		return pr.scanUnsafeValue(ctx, resolved, visitedRefs, depth+1)
	case pdfStream:
		// Inspect only the stream dictionary metadata; never match plain page text bytes.
		return pr.scanUnsafeValue(ctx, x.dict, visitedRefs, depth+1)
	case pdfArray:
		for _, elem := range x {
			if err := pr.scanUnsafeValue(ctx, elem, visitedRefs, depth+1); err != nil {
				return err
			}
		}
		return nil
	case pdfDict:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			switch k {
			case "JS", "JavaScript", "OpenAction", "Launch", "AA":
				return fmt.Errorf("%w: forbidden PDF key /%s", ErrUnsafePDF, k)
			}
		}
		if sRaw, hasS := x["S"]; hasS {
			sResolved, err := pr.resolve(sRaw, 0)
			if err != nil {
				return err
			}
			if nm, ok := sResolved.(pdfName); ok && (nm == "JavaScript" || nm == "Launch") {
				return fmt.Errorf("%w: forbidden PDF action /%s", ErrUnsafePDF, nm)
			}
		}
		for _, k := range keys {
			if err := pr.scanUnsafeValue(ctx, x[k], visitedRefs, depth+1); err != nil {
				return err
			}
		}
		return nil
	default:
		return nil
	}
}

// --- Stream decompression ---

func decodeStream(st pdfStream) ([]byte, error) {
	filterObj := st.dict["Filter"]
	if filterObj == nil {
		if len(st.data) > maxStreamBytes {
			return nil, ErrBudgetExceeded
		}
		return st.data, nil
	}
	var filters []string
	switch f := filterObj.(type) {
	case pdfName:
		filters = []string{string(f)}
	case pdfArray:
		for _, item := range f {
			nm, ok := item.(pdfName)
			if !ok {
				return nil, ErrUnsupportedPDF
			}
			filters = append(filters, string(nm))
		}
	default:
		return nil, ErrUnsupportedPDF
	}
	data := st.data
	for i, f := range filters {
		if f != "FlateDecode" && f != "Fl" {
			return nil, fmt.Errorf("%w: filter %s", ErrUnsupportedPDF, f)
		}
		zr, err := zlib.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, ErrInvalidPDF
		}
		out, readErr := io.ReadAll(io.LimitReader(zr, maxStreamBytes+1))
		closeErr := zr.Close()
		if readErr != nil || closeErr != nil {
			return nil, ErrInvalidPDF
		}
		if len(out) > maxStreamBytes {
			return nil, ErrBudgetExceeded
		}
		data = out
		if parms := decodeParmsFor(st.dict["DecodeParms"], i); parms != nil {
			applied, err := applyPredictor(data, parms)
			if err != nil {
				return nil, err
			}
			data = applied
		}
	}
	return data, nil
}

func decodeParmsFor(raw any, idx int) pdfDict {
	switch v := raw.(type) {
	case pdfDict:
		if idx == 0 {
			return v
		}
	case pdfArray:
		if idx < len(v) {
			if d, ok := v[idx].(pdfDict); ok {
				return d
			}
		}
	}
	return nil
}

func applyPredictor(data []byte, parms pdfDict) ([]byte, error) {
	pred, ok := asInt(parms["Predictor"])
	if !ok || pred == 1 {
		return data, nil
	}
	if pred < 10 || pred > 15 {
		return nil, ErrUnsupportedPDF
	}
	cols := int64(1)
	if v, ok := asInt(parms["Columns"]); ok {
		cols = v
	}
	colors := int64(1)
	if v, ok := asInt(parms["Colors"]); ok {
		colors = v
	}
	bpc := int64(8)
	if v, ok := asInt(parms["BitsPerComponent"]); ok {
		bpc = v
	}
	if cols < 1 || colors < 1 || bpc != 8 {
		return nil, ErrUnsupportedPDF
	}
	bpp := int(colors)
	rowBytes := int(cols * colors)
	stride := rowBytes + 1
	if stride <= 1 || len(data)%stride != 0 {
		return nil, ErrInvalidPDF
	}
	rows := len(data) / stride
	out := make([]byte, rows*rowBytes)
	prev := make([]byte, rowBytes)
	for r := 0; r < rows; r++ {
		filter := data[r*stride]
		src := data[r*stride+1 : (r+1)*stride]
		dst := out[r*rowBytes : (r+1)*rowBytes]
		switch filter {
		case 0:
			copy(dst, src)
		case 1:
			for i := 0; i < rowBytes; i++ {
				left := byte(0)
				if i >= bpp {
					left = dst[i-bpp]
				}
				dst[i] = src[i] + left
			}
		case 2:
			for i := 0; i < rowBytes; i++ {
				dst[i] = src[i] + prev[i]
			}
		case 3:
			for i := 0; i < rowBytes; i++ {
				left := 0
				if i >= bpp {
					left = int(dst[i-bpp])
				}
				dst[i] = src[i] + byte((left+int(prev[i]))/2)
			}
		case 4:
			for i := 0; i < rowBytes; i++ {
				a, b, c := 0, int(prev[i]), 0
				if i >= bpp {
					a = int(dst[i-bpp])
					c = int(prev[i-bpp])
				}
				dst[i] = src[i] + paeth(a, b, c)
			}
		default:
			return nil, ErrUnsupportedPDF
		}
		copy(prev, dst)
	}
	return out, nil
}

func paeth(a, b, c int) byte {
	p := a + b - c
	pa := int(math.Abs(float64(p - a)))
	pb := int(math.Abs(float64(p - b)))
	pc := int(math.Abs(float64(p - c)))
	if pa <= pb && pa <= pc {
		return byte(a)
	}
	if pb <= pc {
		return byte(b)
	}
	return byte(c)
}

// --- Pages & PageLabels ---

func (pr *pdfReader) collectPages(ctx context.Context, node pdfDict, inheritedRes pdfDict, visited map[int]bool, depth, limit int, out *[]pageNode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > 32 {
		return ErrInvalidPDF
	}
	res := inheritedRes
	if rObj, has := node["Resources"]; has {
		resolved, err := pr.resolve(rObj, 0)
		if err != nil {
			return err
		}
		if rd, ok := resolved.(pdfDict); ok {
			res = rd
		}
	}
	typ, _ := node["Type"].(pdfName)
	switch typ {
	case "Page":
		if len(*out)+1 > limit {
			return ErrBudgetExceeded
		}
		*out = append(*out, pageNode{dict: node, resources: res})
		return nil
	case "Pages":
		kidsObj, err := pr.resolve(node["Kids"], 0)
		if err != nil {
			return err
		}
		kids, ok := kidsObj.(pdfArray)
		if !ok {
			return ErrInvalidPDF
		}
		for _, kid := range kids {
			if ref, isRef := kid.(pdfRef); isRef {
				if visited[ref.num] {
					return ErrInvalidPDF
				}
				visited[ref.num] = true
			}
			childObj, err := pr.resolve(kid, 0)
			if err != nil {
				return err
			}
			childDict, ok := childObj.(pdfDict)
			if !ok {
				return ErrInvalidPDF
			}
			if err := pr.collectPages(ctx, childDict, res, visited, depth+1, limit, out); err != nil {
				return err
			}
		}
		return nil
	default:
		return ErrInvalidPDF
	}
}

type pageLabelRule struct {
	startPage int
	style     string
	prefix    string
	startNum  int
}

func (pr *pdfReader) pageLabels(ctx context.Context, root pdfDict, count int) ([]string, error) {
	plRaw, exists := root["PageLabels"]
	if !exists {
		labels := make([]string, count)
		for i := 0; i < count; i++ {
			labels[i] = strconv.Itoa(i + 1)
		}
		return labels, nil
	}
	plObj, err := pr.resolve(plRaw, 0)
	if err != nil {
		return nil, err
	}
	plDict, ok := plObj.(pdfDict)
	if !ok {
		return nil, ErrInvalidPDF
	}
	var rules []pageLabelRule
	seen := make(map[int]bool)
	if err := pr.collectPageLabelTree(ctx, plDict, seen, 0, &rules); err != nil {
		return nil, err
	}
	sort.Slice(rules, func(i, j int) bool { return rules[i].startPage < rules[j].startPage })
	labels := make([]string, count)
	for i := 0; i < count; i++ {
		var active *pageLabelRule
		for j := range rules {
			if rules[j].startPage <= i {
				active = &rules[j]
			} else {
				break
			}
		}
		if active == nil {
			labels[i] = strconv.Itoa(i + 1)
			continue
		}
		num := active.startNum + (i - active.startPage)
		labels[i] = active.prefix + formatLabelNumber(active.style, num)
	}
	return labels, nil
}

func (pr *pdfReader) collectPageLabelTree(ctx context.Context, node pdfDict, visited map[int]bool, depth int, out *[]pageLabelRule) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > 32 {
		return ErrInvalidPDF
	}
	if numsRaw, has := node["Nums"]; has {
		numsObj, err := pr.resolve(numsRaw, 0)
		if err != nil {
			return err
		}
		nums, ok := numsObj.(pdfArray)
		if !ok || len(nums)%2 != 0 {
			return ErrInvalidPDF
		}
		for i := 0; i < len(nums); i += 2 {
			pageIdx, ok := asInt(nums[i])
			if !ok || pageIdx < 0 {
				return ErrInvalidPDF
			}
			valObj, err := pr.resolve(nums[i+1], 0)
			if err != nil {
				return err
			}
			valDict, ok := valObj.(pdfDict)
			if !ok {
				return ErrInvalidPDF
			}
			rule := pageLabelRule{startPage: int(pageIdx), startNum: 1}
			if s, ok := valDict["S"].(pdfName); ok {
				rule.style = string(s)
			}
			if pObj, hasP := valDict["P"]; hasP {
				pRes, err := pr.resolve(pObj, 0)
				if err != nil {
					return err
				}
				ps, ok := pRes.(pdfString)
				if !ok {
					return ErrInvalidPDF
				}
				decoded, err := decodePDFTextString(ps.raw)
				if err != nil {
					return err
				}
				rule.prefix = decoded
			}
			if stObj, hasSt := valDict["St"]; hasSt {
				stVal, ok := asInt(stObj)
				if !ok || stVal < 1 {
					return ErrInvalidPDF
				}
				rule.startNum = int(stVal)
			}
			*out = append(*out, rule)
		}
	}
	if kidsRaw, has := node["Kids"]; has {
		kidsObj, err := pr.resolve(kidsRaw, 0)
		if err != nil {
			return err
		}
		kids, ok := kidsObj.(pdfArray)
		if !ok {
			return ErrInvalidPDF
		}
		for _, kid := range kids {
			if ref, isRef := kid.(pdfRef); isRef {
				if visited[ref.num] {
					return ErrInvalidPDF
				}
				visited[ref.num] = true
			}
			cObj, err := pr.resolve(kid, 0)
			if err != nil {
				return err
			}
			cDict, ok := cObj.(pdfDict)
			if !ok {
				return ErrInvalidPDF
			}
			if err := pr.collectPageLabelTree(ctx, cDict, visited, depth+1, out); err != nil {
				return err
			}
		}
	}
	return nil
}

func formatLabelNumber(style string, n int) string {
	switch style {
	case "D":
		return strconv.Itoa(n)
	case "R":
		return toRoman(n, true)
	case "r":
		return toRoman(n, false)
	case "A":
		return toAlpha(n, 'A')
	case "a":
		return toAlpha(n, 'a')
	default:
		return ""
	}
}

func toRoman(n int, upper bool) string {
	if n <= 0 || n >= 4000 {
		return strconv.Itoa(n)
	}
	vals := []int{1000, 900, 500, 400, 100, 90, 50, 40, 10, 9, 5, 4, 1}
	syms := []string{"M", "CM", "D", "CD", "C", "XC", "L", "XL", "X", "IX", "V", "IV", "I"}
	var b strings.Builder
	for i, v := range vals {
		for n >= v {
			b.WriteString(syms[i])
			n -= v
		}
	}
	if !upper {
		return strings.ToLower(b.String())
	}
	return b.String()
}

func toAlpha(n int, base byte) string {
	if n < 1 {
		return ""
	}
	ch := base + byte((n-1)%26)
	repeat := (n-1)/26 + 1
	return strings.Repeat(string(ch), repeat)
}

func decodePDFTextString(raw []byte) (string, error) {
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		body := raw[2:]
		if len(body)%2 != 0 {
			return "", ErrInvalidPDF
		}
		u16 := make([]uint16, len(body)/2)
		for i := 0; i < len(u16); i++ {
			u16[i] = binary.BigEndian.Uint16(body[i*2:])
		}
		return string(utf16.Decode(u16)), nil
	}
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		s := string(raw[3:])
		if !utf8.ValidString(s) {
			return "", ErrInvalidPDF
		}
		return s, nil
	}
	var b strings.Builder
	for _, c := range raw {
		b.WriteRune(pdfDocEncodingRune(c))
	}
	return b.String(), nil
}

// --- Fonts & ToUnicode CMap ---

type pdfFont struct {
	isType0   bool
	toUnicode *toUnicodeMap
	encoding  [256]rune
}

type toUnicodeMap struct {
	codeLens []int // sorted descending (e.g. 2, 1)
	entries  map[string]string
}

func (f *pdfFont) decode(raw []byte) (string, error) {
	if f == nil {
		// Default fallback: ASCII/WinAnsi
		var b strings.Builder
		for _, c := range raw {
			b.WriteRune(winAnsiRune(c))
		}
		return b.String(), nil
	}
	if f.toUnicode != nil {
		var b strings.Builder
		for i := 0; i < len(raw); {
			matched := false
			for _, cl := range f.toUnicode.codeLens {
				if i+cl <= len(raw) {
					if out, ok := f.toUnicode.entries[string(raw[i:i+cl])]; ok {
						b.WriteString(out)
						i += cl
						matched = true
						break
					}
				}
			}
			if !matched {
				if f.isType0 {
					return "", fmt.Errorf("%w: unmapped Type0 character code", ErrUnsupportedPDF)
				}
				b.WriteRune(f.encoding[raw[i]])
				i++
			}
		}
		return b.String(), nil
	}
	if f.isType0 {
		return "", fmt.Errorf("%w: Type0 font without ToUnicode CMap", ErrUnsupportedPDF)
	}
	var b strings.Builder
	for _, c := range raw {
		b.WriteRune(f.encoding[c])
	}
	return b.String(), nil
}

func (pr *pdfReader) loadFonts(res pdfDict) (map[string]*pdfFont, error) {
	fonts := make(map[string]*pdfFont)
	if res == nil {
		return fonts, nil
	}
	fObj, err := pr.resolve(res["Font"], 0)
	if err != nil || fObj == nil {
		return fonts, err
	}
	fDict, ok := fObj.(pdfDict)
	if !ok {
		return nil, ErrInvalidPDF
	}
	for name, ref := range fDict {
		entryObj, err := pr.resolve(ref, 0)
		if err != nil {
			return nil, err
		}
		fd, ok := entryObj.(pdfDict)
		if !ok {
			continue
		}
		font := &pdfFont{}
		for i := 0; i < 256; i++ {
			font.encoding[i] = winAnsiRune(byte(i))
		}
		if sub, ok := fd["Subtype"].(pdfName); ok && sub == "Type0" {
			font.isType0 = true
		}
		if encObj, hasEnc := fd["Encoding"]; hasEnc {
			resolved, err := pr.resolve(encObj, 0)
			if err != nil {
				return nil, err
			}
			switch e := resolved.(type) {
			case pdfName:
				applyBaseEncoding(&font.encoding, string(e))
			case pdfDict:
				if base, ok := e["BaseEncoding"].(pdfName); ok {
					applyBaseEncoding(&font.encoding, string(base))
				}
				if diffsObj, hasDiff := e["Differences"]; hasDiff {
					diffsRes, err := pr.resolve(diffsObj, 0)
					if err != nil {
						return nil, err
					}
					if diffs, ok := diffsRes.(pdfArray); ok {
						code := 0
						for _, item := range diffs {
							if v, ok := asInt(item); ok {
								code = int(v)
							} else if gn, ok := item.(pdfName); ok {
								if code >= 0 && code < 256 {
									if r, ok := glyphNameRune(string(gn)); ok {
										font.encoding[code] = r
									}
								}
								code++
							}
						}
					}
				}
			}
		}
		if tuRef, hasTU := fd["ToUnicode"]; hasTU {
			tuObj, err := pr.resolve(tuRef, 0)
			if err != nil {
				return nil, err
			}
			if st, ok := tuObj.(pdfStream); ok {
				decoded, err := decodeStream(st)
				if err != nil {
					return nil, err
				}
				cmap, err := parseToUnicodeCMap(decoded)
				if err != nil {
					return nil, err
				}
				font.toUnicode = cmap
			}
		}
		fonts[name] = font
	}
	return fonts, nil
}

func parseToUnicodeCMap(data []byte) (*toUnicodeMap, error) {
	m := &toUnicodeMap{entries: make(map[string]string)}
	lens := make(map[int]bool)
	l := newLexer(data)
	for {
		tok, err := l.nextToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, ErrInvalidPDF
		}
		switch tok {
		case "beginbfchar":
			for {
				t1, err := l.nextToken()
				if err != nil {
					return nil, ErrInvalidPDF
				}
				if t1 == "endbfchar" {
					break
				}
				t2, err := l.nextToken()
				if err != nil {
					return nil, ErrInvalidPDF
				}
				src, ok1 := parseHexBytes(t1)
				dst, ok2 := parseHexBytes(t2)
				if !ok1 || !ok2 || len(src) == 0 || len(src) > 4 {
					return nil, ErrInvalidPDF
				}
				m.entries[string(src)] = decodeUTF16BEBytes(dst)
				lens[len(src)] = true
			}
		case "beginbfrange":
			for {
				t1, err := l.nextToken()
				if err != nil {
					return nil, ErrInvalidPDF
				}
				if t1 == "endbfrange" {
					break
				}
				t2, err := l.nextToken()
				if err != nil {
					return nil, ErrInvalidPDF
				}
				srcLo, ok1 := parseHexBytes(t1)
				srcHi, ok2 := parseHexBytes(t2)
				if !ok1 || !ok2 || len(srcLo) == 0 || len(srcLo) != len(srcHi) || len(srcLo) > 4 {
					return nil, ErrInvalidPDF
				}
				lo := readBEUint(srcLo)
				hi := readBEUint(srcHi)
				if hi < lo || hi-lo > 65536 {
					return nil, ErrInvalidPDF
				}
				l.skipWS()
				if l.pos < len(l.data) && l.data[l.pos] == '[' {
					arrObj, err := l.parseObject(0)
					if err != nil {
						return nil, ErrInvalidPDF
					}
					arr, ok := arrObj.(pdfArray)
					if !ok {
						return nil, ErrInvalidPDF
					}
					for idx := uint64(0); idx <= hi-lo && int(idx) < len(arr); idx++ {
						ps, ok := arr[idx].(pdfString)
						if !ok {
							continue
						}
						key := encodeBEUint(lo+idx, len(srcLo))
						m.entries[string(key)] = decodeUTF16BEBytes(ps.raw)
						lens[len(srcLo)] = true
					}
				} else {
					t3, err := l.nextToken()
					if err != nil {
						return nil, ErrInvalidPDF
					}
					dstStart, ok := parseHexBytes(t3)
					if !ok || len(dstStart) == 0 || len(dstStart)%2 != 0 {
						return nil, ErrInvalidPDF
					}
					base := make([]byte, len(dstStart))
					copy(base, dstStart)
					for idx := uint64(0); idx <= hi-lo; idx++ {
						key := encodeBEUint(lo+idx, len(srcLo))
						m.entries[string(key)] = decodeUTF16BEBytes(base)
						lens[len(srcLo)] = true
						// Increment last uint16 code unit per ISO 32000-1 §9.10.3
						last := binary.BigEndian.Uint16(base[len(base)-2:])
						binary.BigEndian.PutUint16(base[len(base)-2:], last+1)
					}
				}
			}
		}
	}
	for cl := range lens {
		m.codeLens = append(m.codeLens, cl)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(m.codeLens)))
	return m, nil
}

func parseHexBytes(tok string) ([]byte, bool) {
	if len(tok) < 2 || tok[0] != '<' || tok[len(tok)-1] != '>' {
		return nil, false
	}
	inner := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, tok[1:len(tok)-1])
	if len(inner)%2 == 1 {
		inner += "0"
	}
	out, err := hex.DecodeString(inner)
	return out, err == nil
}

func encodeBEUint(v uint64, width int) []byte {
	b := make([]byte, width)
	for i := width - 1; i >= 0; i-- {
		b[i] = byte(v & 0xFF)
		v >>= 8
	}
	return b
}

func decodeUTF16BEBytes(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) == 1 {
		return string(rune(raw[0]))
	}
	if len(raw)%2 != 0 {
		raw = append([]byte{0}, raw...)
	}
	u16 := make([]uint16, len(raw)/2)
	for i := 0; i < len(u16); i++ {
		u16[i] = binary.BigEndian.Uint16(raw[i*2:])
	}
	return string(utf16.Decode(u16))
}

// --- Content stream text extraction ---

func (pr *pdfReader) extractPageText(ctx context.Context, page pageNode) (string, error) {
	contentsRaw, has := page.dict["Contents"]
	if !has {
		return "", ErrNoTextLayer
	}
	contentsObj, err := pr.resolve(contentsRaw, 0)
	if err != nil {
		return "", err
	}
	var streams []pdfStream
	switch c := contentsObj.(type) {
	case pdfStream:
		streams = []pdfStream{c}
	case pdfArray:
		for _, item := range c {
			res, err := pr.resolve(item, 0)
			if err != nil {
				return "", err
			}
			st, ok := res.(pdfStream)
			if !ok {
				return "", ErrInvalidPDF
			}
			streams = append(streams, st)
		}
	default:
		return "", ErrInvalidPDF
	}
	var combined bytes.Buffer
	for _, st := range streams {
		decoded, err := decodeStream(st)
		if err != nil {
			return "", err
		}
		if combined.Len()+len(decoded)+1 > maxStreamBytes {
			return "", ErrBudgetExceeded
		}
		if combined.Len() > 0 {
			combined.WriteByte('\n')
		}
		combined.Write(decoded)
	}
	var out strings.Builder
	if err := pr.runContentStream(ctx, combined.Bytes(), page.resources, 0, &out); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

func (pr *pdfReader) runContentStream(ctx context.Context, content []byte, res pdfDict, depth int, out *strings.Builder) error {
	if depth > maxXObjectDepth {
		return ErrInvalidPDF
	}
	fonts, err := pr.loadFonts(res)
	if err != nil {
		return err
	}
	var xobjects pdfDict
	if res != nil {
		if xObj, err := pr.resolve(res["XObject"], 0); err == nil {
			xobjects, _ = xObj.(pdfDict)
		}
	}

	l := newLexer(content)
	var operands []any
	var curFont *pdfFont
	inText := false
	hasLine := false

	appendNewline := func() {
		if out.Len() > 0 && hasLine {
			s := out.String()
			if s[len(s)-1] != '\n' {
				out.WriteByte('\n')
			}
		}
		hasLine = false
	}

	writeDecoded := func(raw []byte) error {
		s, err := curFont.decode(raw)
		if err != nil {
			return err
		}
		if out.Len()+len(s) > maxPageTextBytes {
			return ErrBudgetExceeded
		}
		if s != "" {
			out.WriteString(s)
			hasLine = true
		}
		return nil
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		l.skipWS()
		if l.pos >= len(l.data) {
			break
		}
		b := l.data[l.pos]
		if b == '(' || b == '<' || b == '[' || b == '/' || b == '+' || b == '-' || b == '.' || (b >= '0' && b <= '9') {
			val, err := l.parseObject(0)
			if err != nil {
				return ErrInvalidPDF
			}
			operands = append(operands, val)
			if len(operands) > 4096 {
				return ErrInvalidPDF
			}
			continue
		}
		op, err := l.nextToken()
		if err != nil {
			break
		}
		switch op {
		case "true":
			operands = append(operands, true)
			continue
		case "false":
			operands = append(operands, false)
			continue
		case "null":
			operands = append(operands, nil)
			continue
		case "BT":
			inText = true
		case "ET":
			if inText {
				appendNewline()
			}
			inText = false
		case "Tf":
			if len(operands) >= 2 {
				if nm, ok := operands[len(operands)-2].(pdfName); ok {
					curFont = fonts[string(nm)]
				}
			}
		case "T*":
			if inText {
				appendNewline()
			}
		case "Td", "TD":
			if inText && len(operands) >= 2 {
				ty, _ := asFloat(operands[len(operands)-1])
				if ty != 0 {
					appendNewline()
				}
			}
		case "Tm":
			if inText && len(operands) >= 6 && hasLine {
				appendNewline()
			}
		case "Tj":
			if inText && len(operands) >= 1 {
				if ps, ok := operands[len(operands)-1].(pdfString); ok {
					if err := writeDecoded(ps.raw); err != nil {
						return err
					}
				}
			}
		case "'":
			if inText && len(operands) >= 1 {
				appendNewline()
				if ps, ok := operands[len(operands)-1].(pdfString); ok {
					if err := writeDecoded(ps.raw); err != nil {
						return err
					}
				}
			}
		case `"`:
			if inText && len(operands) >= 3 {
				appendNewline()
				if ps, ok := operands[len(operands)-1].(pdfString); ok {
					if err := writeDecoded(ps.raw); err != nil {
						return err
					}
				}
			}
		case "TJ":
			if inText && len(operands) >= 1 {
				if arr, ok := operands[len(operands)-1].(pdfArray); ok {
					for _, elem := range arr {
						switch e := elem.(type) {
						case pdfString:
							if err := writeDecoded(e.raw); err != nil {
								return err
							}
						case int64:
							if e <= -180 && hasLine {
								out.WriteByte(' ')
							}
						case float64:
							if e <= -180 && hasLine {
								out.WriteByte(' ')
							}
						}
					}
				}
			}
		case "Do":
			if xobjects != nil && len(operands) >= 1 {
				if nm, ok := operands[len(operands)-1].(pdfName); ok {
					xObj, err := pr.resolve(xobjects[string(nm)], 0)
					if err != nil {
						return err
					}
					if st, ok := xObj.(pdfStream); ok {
						if sub, _ := st.dict["Subtype"].(pdfName); sub == "Form" {
							decoded, err := decodeStream(st)
							if err != nil {
								return err
							}
							formRes := res
							if fr, has := st.dict["Resources"]; has {
								if rObj, err := pr.resolve(fr, 0); err == nil {
									if rd, ok := rObj.(pdfDict); ok {
										formRes = rd
									}
								}
							}
							if err := pr.runContentStream(ctx, decoded, formRes, depth+1, out); err != nil {
								return err
							}
						}
					}
				}
			}
		}
		operands = operands[:0]
	}
	return nil
}

// --- Lexer & object parser ---

type pdfLexer struct {
	data []byte
	pos  int
}

func newLexer(data []byte) *pdfLexer { return &pdfLexer{data: data} }
func (l *pdfLexer) rest() []byte     { return l.data[l.pos:] }

func isPDFWS(b byte) bool {
	return b == 0 || b == '\t' || b == '\n' || b == '\f' || b == '\r' || b == ' '
}

func isPDFDelim(b byte) bool {
	switch b {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}

func (l *pdfLexer) skipWS() {
	for l.pos < len(l.data) {
		if isPDFWS(l.data[l.pos]) {
			l.pos++
			continue
		}
		if l.data[l.pos] == '%' {
			for l.pos < len(l.data) && l.data[l.pos] != '\n' && l.data[l.pos] != '\r' {
				l.pos++
			}
			continue
		}
		break
	}
}

func (l *pdfLexer) nextToken() (string, error) {
	l.skipWS()
	if l.pos >= len(l.data) {
		return "", io.EOF
	}
	if l.data[l.pos] == '<' && l.pos+1 < len(l.data) && l.data[l.pos+1] != '<' {
		start := l.pos
		l.pos++
		for l.pos < len(l.data) && l.data[l.pos] != '>' {
			l.pos++
		}
		if l.pos >= len(l.data) {
			return "", ErrInvalidPDF
		}
		l.pos++
		return string(l.data[start:l.pos]), nil
	}
	if isPDFDelim(l.data[l.pos]) {
		b := l.data[l.pos]
		l.pos++
		return string(b), nil
	}
	start := l.pos
	for l.pos < len(l.data) && !isPDFWS(l.data[l.pos]) && !isPDFDelim(l.data[l.pos]) {
		l.pos++
	}
	return string(l.data[start:l.pos]), nil
}

func (l *pdfLexer) parseObject(depth int) (any, error) {
	if depth > maxObjDepth {
		return nil, ErrInvalidPDF
	}
	l.skipWS()
	if l.pos >= len(l.data) {
		return nil, io.EOF
	}
	switch l.data[l.pos] {
	case '/':
		return l.parseName()
	case '(':
		return l.parseLiteralString()
	case '<':
		if l.pos+1 < len(l.data) && l.data[l.pos+1] == '<' {
			return l.parseDict(depth + 1)
		}
		return l.parseHexString()
	case '[':
		return l.parseArray(depth + 1)
	default:
		tok, err := l.nextToken()
		if err != nil {
			return nil, err
		}
		switch tok {
		case "true":
			return true, nil
		case "false":
			return false, nil
		case "null":
			return nil, nil
		}
		if iv, err := strconv.ParseInt(tok, 10, 64); err == nil {
			saved := l.pos
			t2, e2 := l.nextToken()
			if e2 == nil {
				if gv, e3 := strconv.Atoi(t2); e3 == nil && gv >= 0 {
					t3, e4 := l.nextToken()
					if e4 == nil && t3 == "R" && iv >= 0 {
						return pdfRef{num: int(iv), gen: gv}, nil
					}
				}
			}
			l.pos = saved
			return iv, nil
		}
		if fv, err := strconv.ParseFloat(tok, 64); err == nil {
			return fv, nil
		}
		return tok, nil
	}
}

func (l *pdfLexer) parseName() (pdfName, error) {
	l.pos++ // skip '/'
	var out []byte
	for l.pos < len(l.data) && !isPDFWS(l.data[l.pos]) && !isPDFDelim(l.data[l.pos]) {
		if l.data[l.pos] == '#' && l.pos+2 < len(l.data) {
			v, err := strconv.ParseUint(string(l.data[l.pos+1:l.pos+3]), 16, 8)
			if err == nil {
				out = append(out, byte(v))
				l.pos += 3
				continue
			}
		}
		out = append(out, l.data[l.pos])
		l.pos++
	}
	return pdfName(out), nil
}

func (l *pdfLexer) parseLiteralString() (pdfString, error) {
	l.pos++ // skip '('
	var out []byte
	depth := 1
	for l.pos < len(l.data) && depth > 0 {
		b := l.data[l.pos]
		l.pos++
		switch b {
		case '\\':
			if l.pos >= len(l.data) {
				return pdfString{}, ErrInvalidPDF
			}
			esc := l.data[l.pos]
			l.pos++
			switch esc {
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case '(', ')', '\\':
				out = append(out, esc)
			case '\r':
				if l.pos < len(l.data) && l.data[l.pos] == '\n' {
					l.pos++
				}
			case '\n':
				// line continuation
			default:
				if esc >= '0' && esc <= '7' {
					val := int(esc - '0')
					for k := 0; k < 2 && l.pos < len(l.data) && l.data[l.pos] >= '0' && l.data[l.pos] <= '7'; k++ {
						val = val*8 + int(l.data[l.pos]-'0')
						l.pos++
					}
					out = append(out, byte(val&0xFF))
				} else {
					out = append(out, esc)
				}
			}
		case '(':
			depth++
			out = append(out, '(')
		case ')':
			depth--
			if depth > 0 {
				out = append(out, ')')
			}
		case '\r':
			if l.pos < len(l.data) && l.data[l.pos] == '\n' {
				l.pos++
			}
			out = append(out, '\n')
		default:
			out = append(out, b)
		}
	}
	if depth != 0 {
		return pdfString{}, ErrInvalidPDF
	}
	return pdfString{raw: out}, nil
}

func (l *pdfLexer) parseHexString() (pdfString, error) {
	l.pos++ // skip '<'
	var hexDigits []byte
	for l.pos < len(l.data) && l.data[l.pos] != '>' {
		b := l.data[l.pos]
		l.pos++
		if isPDFWS(b) {
			continue
		}
		hexDigits = append(hexDigits, b)
	}
	if l.pos >= len(l.data) {
		return pdfString{}, ErrInvalidPDF
	}
	l.pos++ // skip '>'
	if len(hexDigits)%2 == 1 {
		hexDigits = append(hexDigits, '0')
	}
	out := make([]byte, len(hexDigits)/2)
	if _, err := hex.Decode(out, hexDigits); err != nil {
		return pdfString{}, ErrInvalidPDF
	}
	return pdfString{raw: out, hex: true}, nil
}

func (l *pdfLexer) parseArray(depth int) (pdfArray, error) {
	l.pos++ // skip '['
	var arr pdfArray
	for {
		l.skipWS()
		if l.pos >= len(l.data) {
			return nil, ErrInvalidPDF
		}
		if l.data[l.pos] == ']' {
			l.pos++
			return arr, nil
		}
		val, err := l.parseObject(depth)
		if err != nil {
			return nil, err
		}
		arr = append(arr, val)
	}
}

func (l *pdfLexer) parseDict(depth int) (pdfDict, error) {
	l.pos += 2 // skip '<<'
	dict := make(pdfDict)
	for {
		l.skipWS()
		if l.pos+1 >= len(l.data) {
			return nil, ErrInvalidPDF
		}
		if l.data[l.pos] == '>' && l.data[l.pos+1] == '>' {
			l.pos += 2
			return dict, nil
		}
		if l.data[l.pos] != '/' {
			return nil, ErrInvalidPDF
		}
		key, err := l.parseName()
		if err != nil {
			return nil, err
		}
		val, err := l.parseObject(depth)
		if err != nil {
			return nil, err
		}
		dict[string(key)] = val
	}
}

func asInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	default:
		return 0, false
	}
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	default:
		return 0, false
	}
}

// --- Character encodings ---

var winAnsiHigh = [32]rune{
	0x20AC, 0xFFFD, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021,
	0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0xFFFD, 0x017D, 0xFFFD,
	0xFFFD, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
	0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0xFFFD, 0x017E, 0x0178,
}

func winAnsiRune(c byte) rune {
	if c >= 0x80 && c <= 0x9F {
		return winAnsiHigh[c-0x80]
	}
	return rune(c)
}

func pdfDocEncodingRune(c byte) rune {
	if c >= 0x80 && c <= 0x9F {
		tbl := [32]rune{
			0x2022, 0x2020, 0x2021, 0x2026, 0x2014, 0x2013, 0x0192, 0x2044,
			0x2039, 0x203A, 0x2212, 0x2030, 0x201E, 0x201C, 0x201D, 0x2018,
			0x2019, 0x201A, 0x2122, 0xFB01, 0xFB02, 0x0141, 0x0152, 0x0160,
			0x0178, 0x017D, 0x0131, 0x0142, 0x0153, 0x0161, 0x017E, 0xFFFD,
		}
		return tbl[c-0x80]
	}
	return rune(c)
}

func applyBaseEncoding(table *[256]rune, name string) {
	switch name {
	case "WinAnsiEncoding":
		for i := 0; i < 256; i++ {
			table[i] = winAnsiRune(byte(i))
		}
	case "PDFDocEncoding":
		for i := 0; i < 256; i++ {
			table[i] = pdfDocEncodingRune(byte(i))
		}
	case "MacRomanEncoding", "StandardEncoding":
		for i := 0; i < 128; i++ {
			table[i] = rune(i)
		}
	}
}

func glyphNameRune(name string) (rune, bool) {
	if len(name) == 1 {
		return rune(name[0]), true
	}
	if strings.HasPrefix(name, "uni") && len(name) == 7 {
		if v, err := strconv.ParseUint(name[3:], 16, 32); err == nil {
			return rune(v), true
		}
	}
	common := map[string]rune{
		"space": ' ', "exclam": '!', "quotedbl": '"', "numbersign": '#', "dollar": '$',
		"percent": '%', "ampersand": '&', "quotesingle": '\'', "parenleft": '(', "parenright": ')',
		"asterisk": '*', "plus": '+', "comma": ',', "hyphen": '-', "period": '.', "slash": '/',
		"zero": '0', "one": '1', "two": '2', "three": '3', "four": '4', "five": '5', "six": '6',
		"seven": '7', "eight": '8', "nine": '9', "colon": ':', "semicolon": ';', "less": '<',
		"equal": '=', "greater": '>', "question": '?', "at": '@', "bracketleft": '[',
		"backslash": '\\', "bracketright": ']', "underscore": '_', "endash": '–', "emdash": '—',
		"quoteleft": '‘', "quoteright": '’', "quotedblleft": '“', "quotedblright": '”',
		"bullet": '•', "ellipsis": '…', "Euro": '€',
	}
	r, ok := common[name]
	return r, ok
}
