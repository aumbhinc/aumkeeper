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

// A percentage is stored as a fraction. The caller is told which cells
// Excel shows that way, and which sheets the owner hid (#1427).
func TestReadXLSXPercentAndHiddenSheets(t *testing.T) {
	sheet := func(cells string) string {
		return `<worksheet><sheetData><row r="1">` + cells + `</row></sheetData></worksheet>`
	}
	sheets, err := Read(workbook(t, map[string]string{
		"xl/workbook.xml":            `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Old" sheetId="1" r:id="a" state="hidden"/><sheet name="Now" sheetId="2" r:id="b"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="a" Target="worksheets/sheet1.xml"/><Relationship Id="b" Target="worksheets/sheet2.xml"/></Relationships>`,
		"xl/styles.xml":              `<styleSheet><numFmts><numFmt numFmtId="164" formatCode="0.0&quot;%&quot;"/><numFmt numFmtId="165" formatCode="#,##0.0%"/></numFmts><cellXfs><xf numFmtId="0"/><xf numFmtId="9"/><xf numFmtId="164"/><xf numFmtId="165"/></cellXfs></styleSheet>`,
		"xl/worksheets/sheet1.xml":   sheet(`<c r="A1" t="inlineStr"><is><t>gone</t></is></c>`),
		"xl/worksheets/sheet2.xml":   sheet(`<c r="A1" s="1"><v>0.5</v></c><c r="B1" s="2"><v>30</v></c><c r="C1" s="3"><v>0.125</v></c><c r="D1"><v>30</v></c>`),
	}))
	if err != nil || len(sheets) != 2 {
		t.Fatal(sheets, err)
	}
	if sheets[0].Name != "Now" || sheets[0].Hidden || sheets[1].Name != "Old" || !sheets[1].Hidden {
		t.Errorf("sheets: %+v", sheets)
	}
	// A % in quotation marks is only text beside the number.
	if r := sheets[0].Rows[0]; !slices.Equal(r.Percent, []bool{true, false, true}) || !slices.Equal(r.Cells, []string{"0.5", "30", "0.125", "30"}) {
		t.Errorf("percent %v cells %q", r.Percent, r.Cells)
	}
}

// Excel stores 00:30 a hair under half an hour. It is shown as Excel
// shows it, not a minute early.
func TestReadXLSXTimesToTheSecond(t *testing.T) {
	rows, err := one(workbook(t, map[string]string{
		"xl/styles.xml":            `<styleSheet><cellXfs><xf numFmtId="0"/><xf numFmtId="20"/></cellXfs></styleSheet>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row r="1"><c r="A1" s="1"><v>0.020833333333333332</v></c><c r="B1" s="1"><v>0.2291666666666667</v></c></row></sheetData></worksheet>`,
	}))
	if err != nil || !slices.Equal(rows[0].Cells, []string{"00:30", "05:30"}) {
		t.Errorf("%v %v", rows, err)
	}
}
