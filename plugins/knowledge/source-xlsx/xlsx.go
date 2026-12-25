package attachmentxlsx

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxInputBytes    = 16 << 20
	maxZipTotalBytes = 256 << 20
	maxZipEntryBytes = 64 << 20
	maxZipEntries    = 20000
	maxSheets        = 64
	maxRows          = 50000
	maxCols          = 256
	maxCells         = 1000000
	maxUnits         = 50000
	maxTextBytes     = 32 << 20
	maxXMLDepth      = 128
)

var (
	ErrInvalidXLSX     = errors.New("invalid or unsupported XLSX workbook")
	ErrInvalidBudget   = errors.New("invalid XLSX parse budget")
	ErrBudgetExceeded  = errors.New("XLSX parse budget exceeded")
	ErrUnsupportedXLSX = errors.New("unsupported XLSX feature (macros or external links)")
)

type Budget struct {
	MaxBytes int
	MaxUnits int
}

type Document struct {
	InputSHA256 string
	InputBytes  int
	Units       []Unit
}

type RowLocation struct {
	Sheet string
	Range string
	Row   int
}

type Cell struct {
	Address string
	Header  string
	Raw     string
	Display string
	Type    string
	Formula string
	Merge   string
}

type Unit struct {
	ID       string
	Text     string
	Location RowLocation
	Cells    []Cell
}

type rawCell struct {
	col        int
	row        int
	address    string
	cellType   string
	value      string
	inlineText string
	formula    string
	hasContent bool
}

type parsedSheet struct {
	rows   int
	cols   int
	cells  map[string]rawCell
	merges []string
}

type xlsxArchive struct {
	workbook      []byte
	relationships []byte
	sharedStrings []byte
	sheets        map[string]parsedSheet
}

// ParseXLSX parses a bounded OOXML .xlsx workbook using only the Go standard
// library. It verifies actual ZIP expansion bytes, rejects macros, external
// links, DTD directives and overlapping merges, and preserves cached formula
// values verbatim without recalculation.
func ParseXLSX(ctx context.Context, raw []byte, budget Budget) (Document, error) {
	if ctx == nil {
		return Document{}, ErrInvalidXLSX
	}
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	if budget.MaxBytes < 1 || budget.MaxUnits < 1 {
		return Document{}, ErrInvalidBudget
	}
	if len(raw) == 0 {
		return Document{}, ErrInvalidXLSX
	}
	if len(raw) > min(budget.MaxBytes, maxInputBytes) {
		return Document{}, ErrBudgetExceeded
	}

	archive, err := inspectArchive(ctx, raw)
	if err != nil {
		return Document{}, err
	}
	shared, err := parseSharedStrings(ctx, archive.sharedStrings)
	if err != nil {
		return Document{}, err
	}
	names, sheets, err := archive.orderedSheets()
	if err != nil {
		return Document{}, err
	}

	unitLimit := min(budget.MaxUnits, maxUnits)
	var units []Unit
	var totalTextBytes int
	for idx, sheetName := range names {
		if err := ctx.Err(); err != nil {
			return Document{}, err
		}
		if sheetName == "" || len(sheetName) > 128 || !utf8.ValidString(sheetName) || strings.ContainsRune(sheetName, 0) {
			return Document{}, ErrInvalidXLSX
		}
		sheetUnits, err := buildSheetUnits(ctx, sheetName, idx+1, sheets[idx], shared, unitLimit-len(units), maxTextBytes-totalTextBytes)
		if err != nil {
			return Document{}, err
		}
		for _, u := range sheetUnits {
			totalTextBytes += len(u.Text)
			units = append(units, u)
		}
	}
	if len(units) == 0 {
		return Document{}, fmt.Errorf("%w: no indexable rows", ErrInvalidXLSX)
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

func inspectArchive(ctx context.Context, raw []byte) (xlsxArchive, error) {
	a := xlsxArchive{sheets: make(map[string]parsedSheet)}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return a, ErrInvalidXLSX
	}
	if len(zr.File) > maxZipEntries {
		return a, ErrBudgetExceeded
	}
	seen := make(map[string]bool, len(zr.File))
	var totalExpanded int64
	totalCells := 0
	for _, entry := range zr.File {
		if err := ctx.Err(); err != nil {
			return a, err
		}
		name := entry.Name
		lower := strings.ToLower(name)
		if name == "" || strings.ContainsAny(name, "\\\x00:") || strings.HasPrefix(name, "/") ||
			name == "." || name == ".." || strings.HasPrefix(name, "../") ||
			path.Clean(name) != strings.TrimSuffix(name, "/") || seen[lower] || entry.Mode()&os.ModeSymlink != 0 {
			return a, ErrInvalidXLSX
		}
		seen[lower] = true
		if strings.Contains(lower, "vbaproject") || strings.HasPrefix(lower, "xl/externallinks/") ||
			strings.HasPrefix(lower, "xl/macrosheets/") || strings.HasPrefix(lower, "xl/dialogsheets/") {
			return a, ErrUnsupportedXLSX
		}
		if entry.Flags&1 != 0 {
			return a, ErrInvalidXLSX
		}
		if entry.UncompressedSize64 > maxZipEntryBytes {
			return a, ErrBudgetExceeded
		}
		rc, err := entry.Open()
		if err != nil {
			return a, ErrInvalidXLSX
		}
		body, readErr := io.ReadAll(io.LimitReader(rc, maxZipEntryBytes+1))
		closeErr := rc.Close()
		if readErr != nil || closeErr != nil {
			return a, ErrInvalidXLSX
		}
		if len(body) > maxZipEntryBytes {
			return a, ErrBudgetExceeded
		}
		if uint64(len(body)) != entry.UncompressedSize64 {
			return a, ErrInvalidXLSX
		}
		totalExpanded += int64(len(body))
		if totalExpanded > maxZipTotalBytes {
			return a, ErrBudgetExceeded
		}
		if strings.HasSuffix(lower, ".xml") || strings.HasSuffix(lower, ".rels") {
			sheet, err := validateAndParseXML(ctx, name, body)
			if err != nil {
				return a, err
			}
			if strings.HasPrefix(name, "xl/worksheets/") && strings.HasSuffix(name, ".xml") {
				if len(a.sheets) >= maxSheets {
					return a, ErrBudgetExceeded
				}
				a.sheets[name] = sheet
				totalCells += len(sheet.cells)
				if totalCells > maxCells {
					return a, ErrBudgetExceeded
				}
			}
		}
		switch name {
		case "xl/workbook.xml":
			a.workbook = body
		case "xl/_rels/workbook.xml.rels":
			a.relationships = body
		case "xl/sharedStrings.xml":
			a.sharedStrings = body
		}
	}
	if len(a.workbook) == 0 || len(a.relationships) == 0 || !seen["[content_types].xml"] {
		return a, ErrInvalidXLSX
	}
	return a, nil
}

func validateAndParseXML(ctx context.Context, name string, body []byte) (parsedSheet, error) {
	isWorksheet := strings.HasPrefix(name, "xl/worksheets/") && strings.HasSuffix(name, ".xml")
	sheet := parsedSheet{cells: make(map[string]rawCell)}
	dec := xml.NewDecoder(bytes.NewReader(body))
	depth, roots := 0, 0
	row, previousRow, previousCol := 0, 0, 0
	var stack []string
	var active *rawCell
	inInlineStr := false
	inPhonetic := false
	var textBuf strings.Builder

	for {
		if err := ctx.Err(); err != nil {
			return sheet, err
		}
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return sheet, ErrInvalidXLSX
		}
		switch t := tok.(type) {
		case xml.Directive:
			return sheet, ErrInvalidXLSX
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(string(t)) != "" {
				return sheet, ErrInvalidXLSX
			}
			if active != nil && len(stack) > 0 {
				leaf := stack[len(stack)-1]
				if (leaf == "v" || leaf == "f") || (inInlineStr && leaf == "t" && !inPhonetic) {
					if len(t) > 0 {
						active.hasContent = true
						textBuf.Write(t)
					}
				}
			}
		case xml.StartElement:
			parent := ""
			if len(stack) > 0 {
				parent = stack[len(stack)-1]
			}
			stack = append(stack, t.Name.Local)
			attrs := make(map[xml.Name]bool, len(t.Attr))
			for _, attr := range t.Attr {
				if attrs[attr.Name] {
					return sheet, ErrInvalidXLSX
				}
				attrs[attr.Name] = true
			}
			if depth == 0 {
				roots++
			}
			depth++
			if depth > maxXMLDepth {
				return sheet, ErrInvalidXLSX
			}
			if t.Name.Local == "Relationship" {
				for _, attr := range t.Attr {
					if attr.Name.Local == "TargetMode" && strings.EqualFold(attr.Value, "External") {
						return sheet, ErrUnsupportedXLSX
					}
				}
			}
			if t.Name.Local == "Override" || t.Name.Local == "Default" {
				for _, attr := range t.Attr {
					lower := strings.ToLower(attr.Value)
					if strings.Contains(lower, "macroenabled") || strings.Contains(lower, "vbaproject") {
						return sheet, ErrUnsupportedXLSX
					}
				}
			}
			if !isWorksheet {
				continue
			}
			if (depth == 1 && t.Name.Local != "worksheet") ||
				(t.Name.Local == "row" && parent != "sheetData") ||
				(t.Name.Local == "c" && parent != "row") {
				return sheet, ErrInvalidXLSX
			}
			switch t.Name.Local {
			case "row":
				rVal, err := strconv.Atoi(xmlAttr(t, "r"))
				if err != nil || rVal <= previousRow || rVal > maxRows {
					return sheet, ErrInvalidXLSX
				}
				row, previousRow, previousCol = rVal, rVal, 0
				if rVal > sheet.rows {
					sheet.rows = rVal
				}
			case "c":
				address := xmlAttr(t, "r")
				col, rVal, err := cellNameToCoords(address)
				if err != nil || row == 0 || rVal != row || col <= previousCol || col > maxCols {
					return sheet, ErrInvalidXLSX
				}
				if coordsToCellName(col, rVal) != address {
					return sheet, ErrInvalidXLSX
				}
				previousCol = col
				if col > sheet.cols {
					sheet.cols = col
				}
				c := rawCell{col: col, row: rVal, address: address, cellType: xmlAttr(t, "t")}
				active = &c
				inInlineStr = false
				inPhonetic = false
				textBuf.Reset()
			case "is":
				if active != nil && parent == "c" {
					inInlineStr = true
					textBuf.Reset()
				}
			case "rPh":
				if inInlineStr {
					inPhonetic = true
				}
			case "v", "f":
				if active != nil && parent == "c" {
					textBuf.Reset()
				}
			case "mergeCell":
				ref := xmlAttr(t, "ref")
				_, _, endRow, endCol, err := parseRange(ref)
				if err != nil || endRow > maxRows || endCol > maxCols {
					return sheet, ErrInvalidXLSX
				}
				if endRow > sheet.rows {
					sheet.rows = endRow
				}
				if endCol > sheet.cols {
					sheet.cols = endCol
				}
				sheet.merges = append(sheet.merges, ref)
			}
		case xml.EndElement:
			stack = stack[:len(stack)-1]
			depth--
			if !isWorksheet {
				continue
			}
			switch t.Name.Local {
			case "v":
				if active != nil && len(stack) > 0 && stack[len(stack)-1] == "c" {
					active.value = textBuf.String()
					textBuf.Reset()
				}
			case "f":
				if active != nil && len(stack) > 0 && stack[len(stack)-1] == "c" {
					active.formula = textBuf.String()
					textBuf.Reset()
				}
			case "rPh":
				inPhonetic = false
			case "is":
				if active != nil && inInlineStr {
					active.inlineText = textBuf.String()
					inInlineStr = false
					textBuf.Reset()
				}
			case "c":
				if active != nil {
					if len(sheet.cells) >= maxCells {
						return sheet, ErrBudgetExceeded
					}
					sheet.cells[active.address] = *active
					active = nil
				}
			case "row":
				row = 0
			}
		}
	}
	if depth != 0 || roots != 1 {
		return sheet, ErrInvalidXLSX
	}
	return sheet, nil
}

func parseSharedStrings(ctx context.Context, body []byte) ([]string, error) {
	if len(body) == 0 {
		return nil, nil
	}
	dec := xml.NewDecoder(bytes.NewReader(body))
	var items []string
	var buf strings.Builder
	inSI := false
	inPhonetic := false
	inT := false
	totalBytes := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, ErrInvalidXLSX
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				buf.Reset()
			case "rPh":
				if inSI {
					inPhonetic = true
				}
			case "t":
				if inSI && !inPhonetic {
					inT = true
				}
			}
		case xml.CharData:
			if inT {
				buf.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "rPh":
				inPhonetic = false
			case "si":
				s := buf.String()
				if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
					return nil, ErrInvalidXLSX
				}
				totalBytes += len(s)
				if totalBytes > maxTextBytes {
					return nil, ErrBudgetExceeded
				}
				items = append(items, s)
				inSI = false
			}
		}
	}
	return items, nil
}

func (a xlsxArchive) orderedSheets() ([]string, []parsedSheet, error) {
	var wb struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
			ID   string `xml:"id,attr"`
		} `xml:"sheets>sheet"`
	}
	var rels struct {
		Items []struct {
			ID     string `xml:"Id,attr"`
			Type   string `xml:"Type,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	if xml.Unmarshal(a.workbook, &wb) != nil || xml.Unmarshal(a.relationships, &rels) != nil ||
		len(wb.Sheets) == 0 || len(wb.Sheets) > maxSheets || len(wb.Sheets) != len(a.sheets) {
		return nil, nil, ErrInvalidXLSX
	}
	targets := make(map[string]string, len(rels.Items))
	seenIDs := make(map[string]bool, len(rels.Items))
	for _, r := range rels.Items {
		if r.ID == "" || seenIDs[r.ID] {
			return nil, nil, ErrInvalidXLSX
		}
		seenIDs[r.ID] = true
		if strings.HasSuffix(r.Type, "/worksheet") {
			if strings.HasPrefix(r.Target, "/") {
				targets[r.ID] = strings.TrimPrefix(r.Target, "/")
			} else {
				targets[r.ID] = path.Join("xl", r.Target)
			}
		}
	}
	names := make([]string, 0, len(wb.Sheets))
	sheets := make([]parsedSheet, 0, len(wb.Sheets))
	seenNames := make(map[string]bool, len(wb.Sheets))
	seenTargets := make(map[string]bool, len(wb.Sheets))
	for _, s := range wb.Sheets {
		target := targets[s.ID]
		sheet, ok := a.sheets[target]
		if s.Name == "" || seenNames[s.Name] || seenTargets[target] || !ok {
			return nil, nil, ErrInvalidXLSX
		}
		seenNames[s.Name] = true
		seenTargets[target] = true
		names = append(names, s.Name)
		sheets = append(sheets, sheet)
	}
	return names, sheets, nil
}

func buildSheetUnits(ctx context.Context, sheetName string, ordinal int, sheet parsedSheet, shared []string, maxRowUnits, remainingText int) ([]Unit, error) {
	mergeAt := make(map[string]string)
	for _, ref := range sheet.merges {
		sc, sr, er, ec, err := parseRange(ref)
		if err != nil {
			return nil, ErrInvalidXLSX
		}
		anchor := coordsToCellName(sc, sr)
		for r := sr; r <= er; r++ {
			for c := sc; c <= ec; c++ {
				addr := coordsToCellName(c, r)
				if mergeAt[addr] != "" {
					return nil, ErrInvalidXLSX
				}
				if addr != anchor {
					if existing, ok := sheet.cells[addr]; ok && existing.hasContent {
						return nil, ErrInvalidXLSX
					}
				}
				mergeAt[addr] = ref
				if len(mergeAt) > maxCells {
					return nil, ErrBudgetExceeded
				}
			}
		}
	}

	var headers []string
	var units []Unit
	textBytes := 0
	for row := 1; row <= sheet.rows; row++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cells := make([]Cell, 0, sheet.cols)
		hasData := false
		for col := 1; col <= sheet.cols; col++ {
			addr := coordsToCellName(col, row)
			c := Cell{Address: addr, Type: "unset", Merge: mergeAt[addr]}
			anchor := c.Merge == "" || strings.HasPrefix(c.Merge, addr+":")
			if anchor {
				if rc, exists := sheet.cells[addr]; exists {
					resolved, err := resolveCell(rc, shared)
					if err != nil {
						return nil, err
					}
					c.Raw = resolved.Raw
					c.Display = resolved.Display
					c.Type = resolved.Type
					c.Formula = resolved.Formula
				}
			}
			if c.Raw != "" || c.Display != "" || c.Formula != "" {
				hasData = true
			}
			cells = append(cells, c)
		}
		if !hasData {
			continue
		}
		if headers == nil {
			headers = make([]string, len(cells))
			for i, c := range cells {
				headers[i] = c.Display
			}
		}
		var content []string
		for i := range cells {
			cells[i].Header = headers[i]
			c := cells[i]
			if c.Display == "" && c.Formula == "" && c.Raw == "" {
				continue
			}
			label := c.Header
			if strings.TrimSpace(label) == "" {
				label = colNumberToName(i + 1)
			}
			value := c.Display
			if value == "" {
				value = c.Raw
			}
			if c.Formula != "" {
				value += " [formula: " + c.Formula + "]"
			}
			content = append(content, label+" — "+value)
		}
		text := strings.Join(content, "\n")
		if strings.TrimSpace(text) == "" || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			return nil, ErrInvalidXLSX
		}
		if len(units)+1 > maxRowUnits {
			return nil, ErrBudgetExceeded
		}
		textBytes += len(text)
		if textBytes > remainingText {
			return nil, ErrBudgetExceeded
		}
		endAddr := coordsToCellName(sheet.cols, row)
		units = append(units, Unit{
			ID:       fmt.Sprintf("sheet-%02d-row-%05d", ordinal, row),
			Text:     text,
			Location: RowLocation{Sheet: sheetName, Range: fmt.Sprintf("A%d:%s", row, endAddr), Row: row},
			Cells:    cells,
		})
	}
	return units, nil
}

func resolveCell(rc rawCell, shared []string) (Cell, error) {
	c := Cell{Address: rc.address, Formula: rc.formula, Type: "unset"}
	if !utf8.ValidString(rc.formula) || strings.ContainsRune(rc.formula, 0) ||
		!utf8.ValidString(rc.value) || strings.ContainsRune(rc.value, 0) ||
		!utf8.ValidString(rc.inlineText) || strings.ContainsRune(rc.inlineText, 0) {
		return Cell{}, ErrInvalidXLSX
	}
	switch rc.cellType {
	case "s":
		idx, err := strconv.Atoi(rc.value)
		if err != nil || idx < 0 || idx >= len(shared) {
			return Cell{}, ErrInvalidXLSX
		}
		c.Raw = shared[idx]
		c.Display = shared[idx]
		c.Type = "shared-string"
	case "inlineStr":
		c.Raw = rc.inlineText
		c.Display = rc.inlineText
		c.Type = "inline-string"
	case "b":
		switch rc.value {
		case "1":
			c.Raw, c.Display = "1", "TRUE"
		case "0":
			c.Raw, c.Display = "0", "FALSE"
		default:
			return Cell{}, ErrInvalidXLSX
		}
		c.Type = "boolean"
	case "str":
		c.Raw = rc.value
		c.Display = rc.value
		if rc.formula != "" {
			c.Type = "formula"
		} else {
			c.Type = "inline-string"
		}
	case "e":
		c.Raw = rc.value
		c.Display = rc.value
		c.Type = "error"
	case "", "n":
		c.Raw = rc.value
		c.Display = rc.value
		if rc.formula != "" {
			c.Type = "formula"
		} else if rc.value != "" {
			c.Type = "number"
		}
	default:
		return Cell{}, ErrInvalidXLSX
	}
	return c, nil
}

func xmlAttr(el xml.StartElement, local string) string {
	for _, a := range el.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

func cellNameToCoords(addr string) (col, row int, err error) {
	if addr == "" || len(addr) > 16 {
		return 0, 0, ErrInvalidXLSX
	}
	i := 0
	for i < len(addr) && addr[i] >= 'A' && addr[i] <= 'Z' {
		col = col*26 + int(addr[i]-'A'+1)
		i++
	}
	if i == 0 || i == len(addr) || addr[i] == '0' {
		return 0, 0, ErrInvalidXLSX
	}
	r, err := strconv.Atoi(addr[i:])
	if err != nil || r < 1 || col < 1 {
		return 0, 0, ErrInvalidXLSX
	}
	return col, r, nil
}

func colNumberToName(col int) string {
	var buf [8]byte
	pos := len(buf)
	for col > 0 {
		col--
		pos--
		buf[pos] = byte('A' + col%26)
		col /= 26
	}
	return string(buf[pos:])
}

func coordsToCellName(col, row int) string {
	return colNumberToName(col) + strconv.Itoa(row)
}

func parseRange(ref string) (sc, sr, er, ec int, err error) {
	start, end, ok := strings.Cut(ref, ":")
	if !ok {
		return 0, 0, 0, 0, ErrInvalidXLSX
	}
	sc, sr, err = cellNameToCoords(start)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	ec, er, err = cellNameToCoords(end)
	if err != nil || sc > ec || sr > er {
		return 0, 0, 0, 0, ErrInvalidXLSX
	}
	return sc, sr, er, ec, nil
}
