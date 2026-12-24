package attachmentxlsx

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func buildTestXLSX(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sampleEntries() map[string]string {
	return map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/></Types>`,
		"xl/workbook.xml": `<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="价格表" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/></Relationships>`,
		"xl/sharedStrings.xml": `<?xml version="1.0" encoding="UTF-8"?><sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="3" uniqueCount="3"><si><t>品名</t></si><si><t>金额</t></si><si><r><t>纸箱</t></r><r><t>A</t></r></si></sst>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row><row r="2"><c r="A2" t="s"><v>2</v></c><c r="B2"><f>10+20</f><v>999</v></c></row></sheetData></worksheet>`,
	}
}

func TestParseXLSXPreservesStaleFormulaCacheAndExactLocations(t *testing.T) {
	raw := buildTestXLSX(t, sampleEntries())
	doc, err := ParseXLSX(context.Background(), raw, Budget{MaxBytes: len(raw), MaxUnits: 10})
	if err != nil {
		t.Fatalf("ParseXLSX failed: %v", err)
	}
	if doc.InputBytes != len(raw) || len(doc.Units) != 2 {
		t.Fatalf("unexpected doc: %+v", doc)
	}
	u0, u1 := doc.Units[0], doc.Units[1]
	if u0.ID != "sheet-01-row-00001" || u0.Location != (RowLocation{Sheet: "价格表", Range: "A1:B1", Row: 1}) {
		t.Fatalf("unexpected row 1: %+v", u0)
	}
	if u1.ID != "sheet-01-row-00002" || u1.Location != (RowLocation{Sheet: "价格表", Range: "A2:B2", Row: 2}) {
		t.Fatalf("unexpected row 2: %+v", u1)
	}
	// Stale cached formula value 999 must be preserved without recalculating 10+20.
	if !strings.Contains(u1.Text, "品名 — 纸箱A") || !strings.Contains(u1.Text, "金额 — 999 [formula: 10+20]") {
		t.Fatalf("formula cache or shared string mismatch: %q", u1.Text)
	}
}

func TestParseXLSXRejectsMacrosDTDAndBudgets(t *testing.T) {
	// Macro workbook rejected
	macro := sampleEntries()
	macro["xl/vbaProject.bin"] = "macro"
	if _, err := ParseXLSX(context.Background(), buildTestXLSX(t, macro), Budget{MaxBytes: 1 << 20, MaxUnits: 10}); !errors.Is(err, ErrUnsupportedXLSX) {
		t.Fatalf("expected ErrUnsupportedXLSX for macro, got %v", err)
	}

	// External relationship rejected
	ext := sampleEntries()
	ext["xl/_rels/workbook.xml.rels"] = `<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/><Relationship Id="rId9" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/externalLinkPath" Target="https://example.invalid/x.xlsx" TargetMode="External"/></Relationships>`
	if _, err := ParseXLSX(context.Background(), buildTestXLSX(t, ext), Budget{MaxBytes: 1 << 20, MaxUnits: 10}); !errors.Is(err, ErrUnsupportedXLSX) {
		t.Fatalf("expected ErrUnsupportedXLSX for external link, got %v", err)
	}

	// DTD directive rejected
	dtd := sampleEntries()
	dtd["xl/sharedStrings.xml"] = `<?xml version="1.0"?><!DOCTYPE sst [<!ENTITY a "x">]><sst><si><t>x</t></si></sst>`
	if _, err := ParseXLSX(context.Background(), buildTestXLSX(t, dtd), Budget{MaxBytes: 1 << 20, MaxUnits: 10}); !errors.Is(err, ErrInvalidXLSX) {
		t.Fatalf("expected ErrInvalidXLSX for DTD, got %v", err)
	}

	// Budget exceeded rejected
	raw := buildTestXLSX(t, sampleEntries())
	if _, err := ParseXLSX(context.Background(), raw, Budget{MaxBytes: len(raw), MaxUnits: 1}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded for unit limit, got %v", err)
	}
	if _, err := ParseXLSX(context.Background(), raw, Budget{MaxBytes: len(raw) - 1, MaxUnits: 10}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded for byte limit, got %v", err)
	}
}

func TestParseXLSXRejectsDataInNonAnchorMergedCell(t *testing.T) {
	badMerge := sampleEntries()
	badMerge["xl/worksheets/sheet1.xml"] = `<?xml version="1.0"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData><row r="1"><c r="A1" t="inlineStr"><is><t>ok</t></is></c><c r="B1" t="inlineStr"><is><t>hidden</t></is></c></row></sheetData><mergeCells count="1"><mergeCell ref="A1:B1"/></mergeCells></worksheet>`
	if _, err := ParseXLSX(context.Background(), buildTestXLSX(t, badMerge), Budget{MaxBytes: 1 << 20, MaxUnits: 10}); !errors.Is(err, ErrInvalidXLSX) {
		t.Fatalf("expected ErrInvalidXLSX for non-anchor merge data, got %v", err)
	}
}
