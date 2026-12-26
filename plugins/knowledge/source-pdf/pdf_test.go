package attachmentpdf

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type testPDFSpec struct {
	pageLabels  string
	catalogAttr string
	pageAttr    string
	extraObjs   []string
	encrypt     bool
	flate       bool
	unicodeCJK  bool
	pages       []string
}

func buildTestPDF(t *testing.T, spec testPDFSpec) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	var offsets []int
	addObj := func(body string) int {
		offsets = append(offsets, buf.Len())
		num := len(offsets)
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", num, body)
		return num
	}

	// Reserve 1=Catalog, 2=Pages
	offsets = append(offsets, 0, 0)

	var fontRef int
	if spec.unicodeCJK {
		cmap := "/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n" +
			"1 begincodespacerange\n<0001> <0004>\nendcodespacerange\n" +
			"4 beginbfchar\n<0001> <9000>\n<0002> <6B3E>\n<0003> <6761>\n<0004> <6B3E>\nendbfchar\n" +
			"endcmap\nend\nend\n"
		tuObj := addObj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(cmap), cmap))
		fontRef = addObj(fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /SyntheticCJK /Encoding /Identity-H /ToUnicode %d 0 R >>", tuObj))
	} else {
		fontRef = addObj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	}

	var pageRefs []string
	for _, streamText := range spec.pages {
		streamBytes := []byte(streamText)
		var contentObj int
		if spec.flate {
			var zbuf bytes.Buffer
			zw := zlib.NewWriter(&zbuf)
			_, _ = zw.Write(streamBytes)
			_ = zw.Close()
			zb := zbuf.Bytes()
			offsets = append(offsets, buf.Len())
			contentObj = len(offsets)
			fmt.Fprintf(&buf, "%d 0 obj\n<< /Filter /FlateDecode /Length %d >>\nstream\n", contentObj, len(zb))
			buf.Write(zb)
			buf.WriteString("\nendstream\nendobj\n")
		} else {
			contentObj = addObj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(streamBytes), streamText))
		}
		pDict := fmt.Sprintf("<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R", fontRef, contentObj)
		if spec.pageAttr != "" {
			pDict += " " + spec.pageAttr
		}
		pDict += " >>"
		pObj := addObj(pDict)
		pageRefs = append(pageRefs, fmt.Sprintf("%d 0 R", pObj))
	}

	for _, extra := range spec.extraObjs {
		addObj(extra)
	}

	offsets[0] = buf.Len()
	cat := "<< /Type /Catalog /Pages 2 0 R"
	if spec.pageLabels != "" {
		cat += " /PageLabels " + spec.pageLabels
	}
	if spec.catalogAttr != "" {
		cat += " " + spec.catalogAttr
	}
	cat += " >>"
	fmt.Fprintf(&buf, "1 0 obj\n%s\nendobj\n", cat)

	offsets[1] = buf.Len()
	fmt.Fprintf(&buf, "2 0 obj\n<< /Type /Pages /Kids [ %s ] /Count %d >>\nendobj\n", strings.Join(pageRefs, " "), len(pageRefs))

	xrefStart := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	trailer := fmt.Sprintf("<< /Size %d /Root 1 0 R", len(offsets)+1)
	if spec.encrypt {
		trailer += " /Encrypt << /V 1 >>"
	}
	trailer += " >>"
	fmt.Fprintf(&buf, "trailer\n%s\nstartxref\n%d\n%%%%EOF\n", trailer, xrefStart)
	return buf.Bytes()
}

func TestParsePDFFlateToUnicodeAndCustomPageLabels(t *testing.T) {
	raw := buildTestPDF(t, testPDFSpec{
		flate:      true,
		pageLabels: "<< /Nums [ 0 << /S /r /St 1 >> 1 << /P (A-) /S /D /St 10 >> ] >>",
		pages: []string{
			"BT /F1 12 Tf 72 720 Td (Intro page) Tj 0 -14 Td [(Line ) -220 (Two)] TJ ET",
			"BT /F1 12 Tf 72 720 Td (Refund policy section) Tj ET",
		},
	})
	doc, err := ParsePDF(context.Background(), raw, Budget{MaxBytes: len(raw), MaxPages: 10})
	if err != nil {
		t.Fatalf("ParsePDF failed: %v", err)
	}
	if len(doc.Units) != 2 || doc.InputBytes != len(raw) {
		t.Fatalf("unexpected doc: %+v", doc)
	}
	if doc.Units[0].ID != "page-1" || doc.Units[0].Location != (PageLocation{PageOrdinal: 1, PageLabel: "i"}) ||
		doc.Units[0].Text != "Intro page\nLine  Two" {
		t.Fatalf("unexpected page 1: %+v", doc.Units[0])
	}
	if doc.Units[1].ID != "page-2" || doc.Units[1].Location != (PageLocation{PageOrdinal: 2, PageLabel: "A-10"}) ||
		doc.Units[1].Text != "Refund policy section" {
		t.Fatalf("unexpected page 2: %+v", doc.Units[1])
	}

	// Verify Type0 + ToUnicode CMap extracts CJK accurately.
	cjkRaw := buildTestPDF(t, testPDFSpec{
		unicodeCJK: true,
		pages:      []string{"BT /F1 12 Tf <0001000200030004> Tj ET"},
	})
	cjkDoc, err := ParsePDF(context.Background(), cjkRaw, Budget{MaxBytes: len(cjkRaw), MaxPages: 5})
	if err != nil || len(cjkDoc.Units) != 1 || cjkDoc.Units[0].Text != "退款条款" || cjkDoc.Units[0].Location.PageLabel != "1" {
		t.Fatalf("CJK ToUnicode failed: doc=%+v err=%v", cjkDoc, err)
	}
}

func TestParsePDFRejectsEncryptedBlankBadLabelAndBudgets(t *testing.T) {
	enc := buildTestPDF(t, testPDFSpec{encrypt: true, pages: []string{"BT /F1 12 Tf (hi) Tj ET"}})
	if _, err := ParsePDF(context.Background(), enc, Budget{MaxBytes: len(enc), MaxPages: 5}); !errors.Is(err, ErrEncryptedPDF) {
		t.Fatalf("expected ErrEncryptedPDF, got %v", err)
	}

	blank := buildTestPDF(t, testPDFSpec{pages: []string{"q 0 0 100 100 re f Q"}})
	if _, err := ParsePDF(context.Background(), blank, Budget{MaxBytes: len(blank), MaxPages: 5}); !errors.Is(err, ErrNoTextLayer) {
		t.Fatalf("expected ErrNoTextLayer for image-only page, got %v", err)
	}

	nulLabel := buildTestPDF(t, testPDFSpec{
		pageLabels: "<< /Nums [ 0 << /P (bad\\000label) >> ] >>",
		pages:      []string{"BT /F1 12 Tf (ok) Tj ET"},
	})
	if _, err := ParsePDF(context.Background(), nulLabel, Budget{MaxBytes: len(nulLabel), MaxPages: 5}); !errors.Is(err, ErrInvalidPDF) {
		t.Fatalf("expected ErrInvalidPDF for NUL page label, got %v", err)
	}

	oversizeLabel := buildTestPDF(t, testPDFSpec{
		pageLabels: fmt.Sprintf("<< /Nums [ 0 << /P (%s) >> ] >>", strings.Repeat("x", 130)),
		pages:      []string{"BT /F1 12 Tf (ok) Tj ET"},
	})
	if _, err := ParsePDF(context.Background(), oversizeLabel, Budget{MaxBytes: len(oversizeLabel), MaxPages: 5}); !errors.Is(err, ErrInvalidPDF) {
		t.Fatalf("expected ErrInvalidPDF for oversize page label, got %v", err)
	}

	twoPages := buildTestPDF(t, testPDFSpec{pages: []string{"BT /F1 12 Tf (p1) Tj ET", "BT /F1 12 Tf (p2) Tj ET"}})
	if _, err := ParsePDF(context.Background(), twoPages, Budget{MaxBytes: len(twoPages), MaxPages: 1}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded for page limit, got %v", err)
	}
}

func TestParsePDFCalibratedLimitsAndOversizeFailClosed(t *testing.T) {
	// 1. Multi-hundred-page manual (150 pages > old 100-page ceiling, <= 500).
	pages150 := make([]string, 150)
	for i := range pages150 {
		pages150[i] = fmt.Sprintf("BT /F1 12 Tf (Manual section %d warranty clause) Tj ET", i+1)
	}
	raw150 := buildTestPDF(t, testPDFSpec{pages: pages150})
	doc150, err := ParsePDF(context.Background(), raw150, Budget{MaxBytes: maxInputBytes, MaxPages: maxPages})
	if err != nil || len(doc150.Units) != 150 {
		t.Fatalf("expected 150 parsed pages, got len=%d err=%v", len(doc150.Units), err)
	}

	// 2. Multi-MB (~9 MiB) valid PDF parses cleanly within 16 MiB ceiling.
	padLines := strings.Repeat("% "+strings.Repeat("P", 1020)+"\n", 9*1024)
	base := buildTestPDF(t, testPDFSpec{pages: []string{"BT /F1 12 Tf (Multi-MB manual content) Tj ET"}})
	var multiMB []byte
	// Build a valid ~9 MiB PDF by placing harmless PDF comment lines inside page content stream before text.
	raw9MB := buildTestPDF(t, testPDFSpec{pages: []string{padLines + "BT /F1 12 Tf (Multi-MB manual content) Tj ET"}})
	_ = base
	_ = multiMB
	if len(raw9MB) <= 8<<20 {
		// FlateDecode compresses repeated comment lines tightly; verify uncompressed/large payload up to 16 MiB via raw size check as well.
		// Pad valid PDF with a harmless trailing comment? No, xref is at tail; instead verify uncompressed stream or >16 MiB fail-closed.
		// Build a valid PDF with >9 MiB raw bytes using high-entropy comment bytes before object 1? No, offsets shift.
		// Use high-entropy deterministic comment inside buildTestPDF stream (incompressible under Flate -> ~9 MiB raw PDF!).
		var ent strings.Builder
		ent.Grow(9<<20 + 64)
		var state uint64 = 0x9e3779b97f4a7c15
		const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
		for ent.Len() < 9<<20 {
			ent.WriteString("% ")
			for j := 0; j < 120; j++ {
				state ^= state << 13
				state ^= state >> 7
				state ^= state << 17
				ent.WriteByte(alphabet[state&63])
			}
			ent.WriteByte('\n')
		}
		ent.WriteString("BT /F1 12 Tf (Multi-MB manual content) Tj ET")
		raw9MB = buildTestPDF(t, testPDFSpec{pages: []string{ent.String()}})
	}
	if len(raw9MB) <= 8<<20 || len(raw9MB) > maxInputBytes {
		t.Fatalf("expected synthetic multi-MB PDF in (8 MiB, 16 MiB], got %d bytes", len(raw9MB))
	}
	doc9MB, err := ParsePDF(context.Background(), raw9MB, Budget{MaxBytes: maxInputBytes, MaxPages: maxPages})
	if err != nil || len(doc9MB.Units) != 1 || !strings.Contains(doc9MB.Units[0].Text, "Multi-MB manual content") {
		t.Fatalf("expected 9 MiB PDF parse to succeed, got len=%d err=%v", len(doc9MB.Units), err)
	}

	// 3. Oversize > 16 MiB fails closed even if caller passes a larger budget.
	oversize := make([]byte, maxInputBytes+1)
	copy(oversize, "%PDF-1.4\n")
	if _, err := ParsePDF(context.Background(), oversize, Budget{MaxBytes: maxInputBytes * 2, MaxPages: maxPages}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded for >16 MiB PDF, got %v", err)
	}

	// 4. Page count > 1000 fails closed even if caller passes MaxPages > 1000.
	pages1001 := make([]string, maxPages+1)
	for i := range pages1001 {
		pages1001[i] = "BT /F1 12 Tf (p) Tj ET"
	}
	raw1001 := buildTestPDF(t, testPDFSpec{pages: pages1001})
	if _, err := ParsePDF(context.Background(), raw1001, Budget{MaxBytes: maxInputBytes, MaxPages: maxPages + 100}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded for >%d pages, got %v", maxPages, err)
	}
}

func TestParsePDFRejectsEmbeddedScriptsAndActiveActions(t *testing.T) {
	cases := []struct {
		name string
		spec testPDFSpec
	}{
		{
			name: "catalog-openaction-javascript",
			spec: testPDFSpec{
				catalogAttr: "/OpenAction << /Type /Action /S /JavaScript /JS (app.alert(1)) >>",
				pages:       []string{"BT /F1 12 Tf (safe text) Tj ET"},
			},
		},
		{
			name: "catalog-names-javascript",
			spec: testPDFSpec{
				catalogAttr: "/Names << /JavaScript << /Names [ (init) << /S /JavaScript /JS (1+1) >> ] >> >>",
				pages:       []string{"BT /F1 12 Tf (safe text) Tj ET"},
			},
		},
		{
			name: "page-annotation-launch-action",
			spec: testPDFSpec{
				pageAttr: "/Annots [ << /Type /Annot /Subtype /Link /A << /Type /Action /S /Launch /F (cmd.exe) >> >> ]",
				pages:    []string{"BT /F1 12 Tf (safe text) Tj ET"},
			},
		},
		{
			name: "page-additional-actions-aa",
			spec: testPDFSpec{
				pageAttr: "/AA << /O << /S /JavaScript /JS (app.alert(2)) >> >>",
				pages:    []string{"BT /F1 12 Tf (safe text) Tj ET"},
			},
		},
		{
			name: "hex-escaped-javascript-name",
			spec: testPDFSpec{
				pageAttr: "/Annots [ << /Type /Annot /A << /S /Java#53cript /J#53 (evil()) >> >> ]",
				pages:    []string{"BT /F1 12 Tf (safe text) Tj ET"},
			},
		},
		{
			name: "indirect-xref-launch-object",
			spec: testPDFSpec{
				extraObjs: []string{"<< /Type /Action /S /Launch /F (calc.exe) >>"},
				pages:     []string{"BT /F1 12 Tf (safe text) Tj ET"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildTestPDF(t, tc.spec)
			if _, err := ParsePDF(context.Background(), raw, Budget{MaxBytes: len(raw), MaxPages: 5}); !errors.Is(err, ErrUnsafePDF) {
				t.Fatalf("%s: expected ErrUnsafePDF, got %v", tc.name, err)
			}
		})
	}

	// Plain text mentioning /JS, /JavaScript, /OpenAction, or /Launch in content stream must NOT false-positive.
	benign := buildTestPDF(t, testPDFSpec{
		pages: []string{"BT /F1 12 Tf (Security note: blocks /JS /JavaScript /OpenAction /Launch) Tj ET"},
	})
	doc, err := ParsePDF(context.Background(), benign, Budget{MaxBytes: len(benign), MaxPages: 5})
	if err != nil || len(doc.Units) != 1 || !strings.Contains(doc.Units[0].Text, "/JavaScript") {
		t.Fatalf("benign PDF mentioning script keywords in text failed: doc=%+v err=%v", doc, err)
	}
}
