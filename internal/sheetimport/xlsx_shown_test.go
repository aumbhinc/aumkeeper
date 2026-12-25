package sheetimport

import (
	"slices"
	"testing"
)

// A workbook is read as Excel shows it: codes with their zeros, dates as
// dates, words merged over several rows in each of them (#1395).
func TestReadXLSXAsShown(t *testing.T) {
	rows, err := one(workbook(t, map[string]string{
		"xl/styles.xml": `<styleSheet><numFmts><numFmt numFmtId="164" formatCode="00000"/><numFmt numFmtId="165" formatCode="000\-000"/><numFmt numFmtId="166" formatCode="&quot;$&quot;#,##0.00_);[Red]\(&quot;$&quot;#,##0.00\)"/><numFmt numFmtId="167" formatCode="[$-409]d\-mmm;@"/></numFmts>` +
			`<cellStyleXfs><xf numFmtId="14"/></cellStyleXfs><cellXfs><xf numFmtId="0"/><xf numFmtId="164"/><xf numFmtId="165"/><xf numFmtId="166"/><xf numFmtId="167"/><xf numFmtId="14"/></cellXfs></styleSheet>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData>` +
			`<row r="1"><c r="A1" t="inlineStr"><is><t>Pizza</t></is></c><c r="B1" s="1"><v>123</v></c><c r="C1" s="2"><v>1234</v></c><c r="D1" s="3"><v>1250.5</v></c><c r="E1" s="4"><v>46085</v></c><c r="F1"><v>7</v></c></row>` +
			`<row r="2" hidden="1"><c r="A2"/><c r="B2" s="1"><v>1234567</v></c><c r="E2" s="5"><v>46085.5</v></c></row>` +
			`<row r="3"><c r="B3"><v>123</v></c></row></sheetData>` +
			`<mergeCells count="2"><mergeCell ref="A1:A2"/><mergeCell ref="F1:F3"/></mergeCells></worksheet>`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	for n, want := range [][]string{
		{"Pizza", "00123", "001-234", "1250.5", "2026-03-04", "7"},
		{"Pizza", "1234567", "", "", "2026-03-04"},
		{"", "123"},
	} {
		if !slices.Equal(rows[n].Cells, want) || rows[n].Hidden != (n == 1) {
			t.Errorf("row %d: %q hidden %v, want %q", n+1, rows[n].Cells, rows[n].Hidden, want)
		}
	}
}

// Excel for Mac and MS-DOS text have accents of their own.
func TestReadOldCharacterSets(t *testing.T) {
	for src, want := range map[string]string{
		"name\rCaf\x8E Jalape\x96o\r":     "Café Jalapeño",
		"name\r\nCaf\x8E\r\n":             "Café",
		"name\r\nCaf\x82 Jalape\xA4o\n":   "Café Jalapeño",
		"name\r\nCaf\xE9 \x96 5\x92 \x84": "Café – 5’ „",
		"name\n\x8Eenith\n":               "Ženith",
		"name\n'00123\n":                  "00123",
		"name\n'47 Cap\n":                 "'47 Cap",
	} {
		rows, err := one([]byte(src))
		if err != nil || rows[1].Cells[0] != want {
			t.Errorf("%q: %v %v, want %q", src, rows, err, want)
		}
	}
}
