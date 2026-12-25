package services

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

// staffBook is an .xlsx with one sheet, whose styles 1 to 3 show a number
// with zeros in front.
func staffBook(t *testing.T, rows, merged string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range map[string]string{
		"xl/styles.xml": `<styleSheet><numFmts><numFmt numFmtId="164" formatCode="0000000000"/><numFmt numFmtId="165" formatCode="000\-000\-0000"/><numFmt numFmtId="166" formatCode="000\-00\-0000"/></numFmts>` +
			`<cellXfs><xf numFmtId="0"/><xf numFmtId="164"/><xf numFmtId="165"/><xf numFmtId="166"/></cellXfs></styleSheet>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData>` + rows + `</sheetData><mergeCells>` + merged + `</mergeCells></worksheet>`,
	} {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func staffCell(ref, v string) string {
	return `<c r="` + ref + `" t="inlineStr"><is><t>` + v + `</t></is></c>`
}

// The reader repeats a merged cell in each of its rows. A heading merged
// over two rows is still a heading, not a person called Name.
func TestStaffWorkbookHeadingsOverTwoRows(t *testing.T) {
	person := `<row r="3">` + staffCell("A3", "Ana Lee") + staffCell("B3", "Cook") + staffCell("C3", "555-123-4567") + staffCell("D3", "ana@example.com") + `</row>`
	for name, c := range map[string]struct{ rows, merged string }{
		"both merged": {
			`<row r="1">` + staffCell("A1", "Name") + staffCell("B1", "Role") + staffCell("C1", "Contact") + `</row><row r="2">` + staffCell("C2", "Phone") + staffCell("D2", "Email") + `</row>`,
			`<mergeCell ref="A1:A2"/><mergeCell ref="B1:B2"/><mergeCell ref="C1:D1"/>`,
		},
		"a note under one": {
			`<row r="1">` + staffCell("A1", "Name") + staffCell("B1", "Role") + staffCell("C1", "Phone") + staffCell("D1", "Email") + `</row><row r="2">` + staffCell("B2", "at the shop") + `</row>`,
			`<mergeCell ref="A1:A2"/>`,
		},
	} {
		plan, err := parseStaffList(staffBook(t, c.rows+person, c.merged))
		if err != nil || len(plan.Lines) != 1 {
			t.Errorf("%s: %v, %+v", name, err, plan.Lines)
			continue
		}
		if l := plan.Lines[0]; l.Line != 3 || l.Staff.FirstName != "Ana" || l.Staff.LastName != "Lee" || l.Staff.Role != "Cook" || l.Staff.PhoneNumber != "555-123-4567" || l.Staff.Email != "ana@example.com" {
			t.Errorf("%s: %+v", name, l)
		}
	}
}

// The reader shows a number with the zeros of its format. Nine digits are
// taken out all the same, and a phone number stays.
func TestStaffWorkbookNumbersWithZeros(t *testing.T) {
	number := func(style, v string) string { return `<c r="B2" s="` + style + `"><v>` + v + `</v></c>` }
	for _, heads := range []string{"", `<row r="1">` + staffCell("A1", "Name") + staffCell("B1", "Phone") + `</row>`} {
		for _, style := range []string{"1", "2", "3"} {
			plan, err := parseStaffList(staffBook(t, heads+`<row r="2">`+staffCell("A2", "Ana")+number(style, "123456789")+`</row>`, ""))
			if err != nil || len(plan.Lines) != 1 || !plan.Removed || strings.Contains(plan.Text, "6789") || plan.Lines[0].Staff.PhoneNumber != "" {
				t.Errorf("style %s: %v, %+v", style, err, plan)
			}
		}
		plan, err := parseStaffList(staffBook(t, heads+`<row r="2">`+staffCell("A2", "Ana")+number("2", "5551234567")+`</row>`, ""))
		if err != nil || len(plan.Lines) != 1 || plan.Lines[0].Staff.PhoneNumber != "555-123-4567" {
			t.Errorf("phone: %v, %+v", err, plan)
		}
	}
}
