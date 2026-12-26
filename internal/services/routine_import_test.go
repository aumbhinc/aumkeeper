package services

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"aumkeeper/internal/routines"
	"aumkeeper/internal/sheetimport"
)

// testWorkbook is an .xlsx file with one worksheet per entry of sheets,
// in order. A name that starts with ~ is a hidden sheet.
func testWorkbook(t *testing.T, styles string, sheets ...[2]string) []byte {
	t.Helper()
	parts := map[string]string{}
	var list, rels strings.Builder
	for i, s := range sheets {
		name, state := s[0], ""
		if n, ok := strings.CutPrefix(name, "~"); ok {
			name, state = n, ` state="hidden"`
		}
		fmt.Fprintf(&list, `<sheet name="%s" sheetId="%d" r:id="r%d"%s/>`, name, i+1, i+1, state)
		fmt.Fprintf(&rels, `<Relationship Id="r%d" Target="worksheets/sheet%d.xml"/>`, i+1, i+1)
		parts[fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1)] = `<worksheet><sheetData>` + s[1] + `</sheetData></worksheet>`
	}
	parts["xl/workbook.xml"] = `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>` + list.String() + `</sheets></workbook>`
	parts["xl/_rels/workbook.xml.rels"] = `<Relationships>` + rels.String() + `</Relationships>`
	if styles != "" {
		parts["xl/styles.xml"] = styles
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range parts {
		w, _ := z.Create(name)
		_, _ = w.Write([]byte(body))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// textRows writes rows of text as worksheet XML.
func textRows(rows ...[]string) string {
	var b strings.Builder
	for r, row := range rows {
		fmt.Fprintf(&b, `<row r="%d">`, r+1)
		for c, v := range row {
			if v != "" {
				fmt.Fprintf(&b, `<c r="%s%d" t="inlineStr"><is><t>%s</t></is></c>`, columnLetters(c), r+1, escapeXML(v))
			}
		}
		b.WriteString(`</row>`)
	}
	return b.String()
}

func csvOf(rows ...[]string) []byte {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	_ = w.WriteAll(rows)
	return b.Bytes()
}

// readRoutineFile reads the one sheet of a file the way an import does.
func readRoutineFile(t *testing.T, src []byte) ([]ImportedRoutine, error) {
	t.Helper()
	sheets, err := sheetimport.Read(src)
	if err != nil {
		t.Fatal(err)
	}
	return routineRows(sheets[0].Rows)
}

// The template is read back by the import, from Excel and from CSV alike,
// and shows every kind of timing.
func TestRoutineTemplateImports(t *testing.T) {
	book, err := RoutineTemplateXLSX()
	if err != nil {
		t.Fatal(err)
	}
	fromExcel, err := readRoutineFile(t, book)
	if err != nil {
		t.Fatal(err)
	}
	fromCSV, err := readRoutineFile(t, csvOf(RoutineTemplate()...))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fromExcel, fromCSV) {
		t.Errorf("Excel and CSV differ:\n%+v\n%+v", fromExcel, fromCSV)
	}
	kinds := map[string]bool{}
	for _, r := range fromExcel {
		c, err := routines.ParseCadence(r.Cadence)
		if err != nil {
			t.Fatal(err)
		}
		kind := string(c.Unit)
		switch {
		case c.Window != nil:
			kind += " window"
		case c.Kitchen:
			kind += " kitchen"
		case c.Night:
			kind += " night"
		case c.BeforeNight > 0:
			kind += " before night"
		case c.Unit == routines.Months && c.Every == 3:
			kind = "quarterly"
		}
		if kinds[kind] {
			t.Errorf("two examples of %s", kind)
		}
		kinds[kind] = true
	}
	if len(kinds) != 11 {
		t.Errorf("%d kinds of timing: %v", len(kinds), kinds)
	}
}

// Excel and CSV refuse the same things, each with the row it is on.
func TestRoutineImportRefusesTheSameFromExcelAndCSV(t *testing.T) {
	head := []string{"title", "how_often", "steps", "approval"}
	for _, c := range []struct {
		rows [][]string
		want string
	}{
		{[][]string{{"title", "how_often", "steps", "colour"}, {"X", "daily", "Do it", "red"}}, "not one of ours"},
		{[][]string{{"title", "how_often", "steps", "Title"}, {"X", "daily", "Do it", "Y"}}, "is there twice"},
		{[][]string{head, {"X", "daily at 10:00", "Do it", "perhaps"}}, `Row 2: approval should be yes or no, not "perhaps"`},
		{[][]string{head, {"X", "daily", "Do it", "yes"}, {"Y", "whenever", "Do it", "no"}}, `Row 3: how often "whenever"`},
		{[][]string{head, {"X", "daily", "Do it"}, {"x", "daily", "Again"}}, "Row 3: same title as row 2"},
		{[][]string{{"title", "steps"}, {"X", "Do it"}}, "needs the columns title, how_often and steps"},
	} {
		book := testWorkbook(t, "", [2]string{"Routines", textRows(c.rows...)})
		var long [][]string
		for _, r := range c.rows { // CSV keeps empty cells to the end
			long = append(long, append(r, make([]string, len(c.rows[0])-len(r))...))
		}
		for kind, src := range map[string][]byte{"Excel": book, "CSV": csvOf(long...)} {
			if _, err := readRoutineFile(t, src); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s %q: %v, want %q", kind, c.rows, err, c.want)
			}
		}
	}
	// A cell without a heading: in CSV it may be a stray comma.
	book := testWorkbook(t, "", [2]string{"Routines", textRows([]string{"title", "how_often", "steps"}, []string{"X", "daily", "Do it", "", "lost"})})
	if _, err := readRoutineFile(t, book); err == nil || !strings.Contains(err.Error(), "Row 2: column E has a value but no heading") {
		t.Errorf("Excel: %v", err)
	}
	if _, err := readRoutineFile(t, []byte("title,how_often,steps\nX,daily,Do it,lost\n")); err == nil || !strings.Contains(err.Error(), "Row 2: it has more cells than headings") {
		t.Errorf("CSV: %v", err)
	}
}

// Excel dates, times and percentages are never read as something else.
func TestRoutineImportRefusesExcelDatesAndTimes(t *testing.T) {
	styles := `<styleSheet><cellXfs><xf numFmtId="0"/><xf numFmtId="20"/><xf numFmtId="9"/><xf numFmtId="14"/></cellXfs></styleSheet>`
	head := `<row r="1"><c r="A1" t="inlineStr"><is><t>title</t></is></c><c r="B1" t="inlineStr"><is><t>how_often</t></is></c><c r="C1" t="inlineStr"><is><t>steps</t></is></c><c r="D1" t="inlineStr"><is><t>due_minutes</t></is></c></row>`
	row := func(n int, how, due string) string {
		return fmt.Sprintf(`<row r="%d"><c r="A%d" t="inlineStr"><is><t>Job %d</t></is></c>%s<c r="C%d" t="inlineStr"><is><t>Do it</t></is></c>%s</row>`,
			n, n, n, strings.ReplaceAll(how, "@", fmt.Sprint(n)), n, strings.ReplaceAll(due, "@", fmt.Sprint(n)))
	}
	text := func(col, v string) string { return `<c r="` + col + `@" t="inlineStr"><is><t>` + v + `</t></is></c>` }
	for _, c := range []struct{ how, due, want string }{
		{`<c r="B@" s="1"><v>0.2291666666666667</v></c>`, "", "Row 2: how_often should be words, like daily at 05:30, but Excel made it a time (05:30)"},
		{`<c r="B@" s="3"><v>46085</v></c>`, "", "Row 2: how_often should be words, like daily at 05:30, but Excel made it a date (2026-03-04)"},
		{text("B", "daily"), `<c r="D@" s="1"><v>0.020833333333333332</v></c>`, "Row 2: due_minutes should be a whole number of minutes, like 30, but Excel made it a time (00:30)"},
		{text("B", "daily"), `<c r="D@" s="2"><v>0.3</v></c>`, "Row 2: due_minutes should be a whole number of minutes, like 30, but Excel shows it as a percentage"},
		{text("B", "daily"), `<c r="D@" s="2"><v>30</v></c>`, "Excel shows it as a percentage"},
		{text("B", "daily"), `<c r="D@"><f>A1</f></c>`, "Row 2: column D shows #FORMULA!, a formula without a value"},
		{text("B", "daily"), `<c r="D@" t="e"><v>#REF!</v></c>`, "column D shows #REF!"},
	} {
		book := testWorkbook(t, styles, [2]string{"Routines", head + row(2, c.how, c.due)})
		if _, err := readRoutineFile(t, book); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %s: %v, want %q", c.how, c.due, err, c.want)
		}
	}
	// A plain number of minutes is read, and so are steps on several lines.
	book := testWorkbook(t, styles, [2]string{"Routines", head + row(2, text("B", "daily at 05:30"), `<c r="D@"><v>30</v></c>`) +
		`<row r="3"><c r="A3" t="inlineStr"><is><t>Lines</t></is></c><c r="B3" t="inlineStr"><is><t>shift start</t></is></c><c r="C3" t="inlineStr"><is><t>One&#10;Two | Three</t></is></c></row>`})
	got, err := readRoutineFile(t, book)
	if err != nil || len(got) != 2 || got[0].DueMinutes != 30 || got[0].Line != 2 || !reflect.DeepEqual(got[1].Steps, []string{"One", "Two", "Three"}) {
		t.Fatalf("%+v %v", got, err)
	}
}

// With two sheets the owner picks one. A hidden one is never read unasked.
func TestRoutineImportPicksASheet(t *testing.T) {
	rows := textRows([]string{"title", "how_often", "steps"}, []string{"X", "daily", "Do it"})
	read := func(sheets ...[2]string) []sheetimport.Sheet {
		t.Helper()
		out, err := sheetimport.Read(testWorkbook(t, "", sheets...))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, c := range []struct {
		sheets []sheetimport.Sheet
		name   string
		want   int
	}{
		{read([2]string{"A", rows}), "", 0},
		{read([2]string{"A", rows}, [2]string{"B", rows}), "", -1},
		{read([2]string{"A", rows}, [2]string{"B", rows}), "B", 1},
		{read([2]string{"~Old", rows}, [2]string{"Now", rows}), "", 0}, // the hidden one is listed last
		{read([2]string{"~Old", rows}), "", -1},                        // hidden, even if it is the only one
		{read([2]string{"~Old", rows}, [2]string{"~Older", rows}), "", -1},
	} {
		got, err := pickSheet(c.sheets, c.name)
		if err != nil || got != c.want {
			t.Errorf("%+v %q: %d %v, want %d", c.sheets, c.name, got, err, c.want)
		}
	}
	if _, err := pickSheet(read([2]string{"A", rows}), "Z"); err == nil {
		t.Error("a sheet that isn't there was read")
	}
}
