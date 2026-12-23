package sheetimport

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"strings"
	"testing"
)

func workbook(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range parts {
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

func show(rows []Row) string {
	var out []string
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%d:%q", r.Line, r.Cells))
	}
	return strings.Join(out, " ")
}

// A workbook with a hidden first sheet, rich text, a phonetic guide, a
// formula, an error, a skipped cell and Excel's floating-point noise.
func TestReadWorkbook(t *testing.T) {
	src := workbook(t, map[string]string{
		"xl/workbook.xml": `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>
			<sheet name="Lists" sheetId="1" state="hidden" r:id="rId1"/><sheet name="Items" sheetId="2" r:id="rId2"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/><Relationship Id="rId2" Target="/xl/worksheets/sheet2.xml"/></Relationships>`,
		"xl/sharedStrings.xml":       `<sst><si><t>Name</t></si><si><r><t>Green </t></r><r><t>tea</t></r><rPh><t>no</t></rPh></si></sst>`,
		"xl/worksheets/sheet1.xml":   `<worksheet><sheetData><row r="1"><c r="A1"><v>9</v></c></row></sheetData></worksheet>`,
		"xl/worksheets/sheet2.xml": `<worksheet><sheetData><row r="3"><c r="A3" t="s"><v>0</v></c><c r="C3" t="inlineStr"><is><t>Price</t></is></c></row>
			<row r="4"><c r="A4" t="s"><v>1</v></c><c r="B4"><f>1+1</f><v>123456789012</v></c><c r="C4"><v>12.499999999999998</v></c><c r="D4" t="e"><v>#N/A</v></c></row><row r="5"/></sheetData></worksheet>`,
	})
	rows, err := Read(src)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := show(rows), `3:["Name" "" "Price"] 4:["Green tea" "123456789012" "12.5" "#N/A"]`; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// Small files that unpack to far more than they hold are refused.
func TestReadRefusesWorkbookBombs(t *testing.T) {
	long := strings.Repeat("a", 1<<20)
	for name, parts := range map[string]map[string]string{
		"one text in many cells": {
			"xl/sharedStrings.xml":     "<sst><si><t>" + long + "</t></si></sst>",
			"xl/worksheets/sheet1.xml": "<worksheet><sheetData>" + strings.Repeat(`<row><c t="s"><v>0</v></c></row>`, 100) + "</sheetData></worksheet>",
		},
		"many texts": {
			"xl/sharedStrings.xml":     "<sst>" + strings.Repeat("<si><t>"+long+"</t></si>", 40) + "</sst>",
			"xl/worksheets/sheet1.xml": "<worksheet/>",
		},
		"deep nesting":      {"xl/worksheets/sheet1.xml": "<worksheet><sheetData>" + strings.Repeat("<a>", 1000)},
		"one long tag":      {"xl/worksheets/sheet1.xml": "<worksheet><sheetData><row " + strings.Repeat(`a="" `, 60_000) + "/></sheetData></worksheet>"},
		"long comment":      {"xl/worksheets/sheet1.xml": "<worksheet><!--" + strings.Repeat("<>", 1000) + "--></worksheet>"},
		"cell of many runs": {"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c t="inlineStr"><is>` + strings.Repeat("<t>"+strings.Repeat("a", 1000)+"</t>", 200) + "</is></c></row></sheetData></worksheet>"},
		"unreadable list of sheets": {
			"xl/workbook.xml":            "<workbook><!-- x --></workbook>",
			"xl/_rels/workbook.xml.rels": "<Relationships/>",
			"xl/worksheets/sheet1.xml":   "<worksheet><sheetData><row><c><v>1</v></c></row></sheetData></worksheet>",
		},
		"document type": {"xl/worksheets/sheet1.xml": "<!DOCTYPE a [<!ENTITY b 'c'>]><worksheet/>"},
		"too many rows": {"xl/worksheets/sheet1.xml": "<worksheet><sheetData>" + strings.Repeat(`<row><c><v>1</v></c></row>`, MaxRows+1) + "</sheetData></worksheet>"},
	} {
		if _, err := Read(workbook(t, parts)); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An empty cell keeps its place, whatever separates the cells.
func TestReadKeepsEmptyCells(t *testing.T) {
	for _, sep := range []string{",", ";", "\t"} {
		src := strings.ReplaceAll("name|cost|price|stock\nTea||5.00|12\n|| |7\nMug|\"1\"||\n", "|", sep)
		rows, err := Read([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		if got, want := show(rows), `1:["name" "cost" "price" "stock"] 2:["Tea" "" "5.00" "12"] 3:["" "" "" "7"] 4:["Mug" "1"]`; got != want {
			t.Errorf("%q:\ngot  %s\nwant %s", sep, got, want)
		}
	}
}

func TestReadUTF16(t *testing.T) {
	rows, err := Read([]byte("\xff\xfeN\x00a\x00m\x00e\x00\t\x00Q\x00\n\x00T\x00e\x00a\x00\t\x002\x00\n\x00"))
	if err != nil || len(rows) != 2 || rows[1].Cells[0] != "Tea" || rows[1].Cells[1] != "2" {
		t.Fatalf("%s %v", show(rows), err)
	}
}

// The decoder keeps every open tag and every attribute, so a file of a few
// kilobytes could take gigabytes.
func TestReadHostileFilesStaySmall(t *testing.T) {
	for name, src := range map[string][]byte{
		"nested tags": workbook(t, map[string]string{"xl/worksheets/sheet1.xml": "<worksheet><sheetData>" + strings.Repeat("<a>", 5<<20)}),
		"attributes":  workbook(t, map[string]string{"xl/worksheets/sheet1.xml": "<worksheet><sheetData><row " + strings.Repeat(`a="" `, 3<<20) + "/>"}),
		"quoted >":    workbook(t, map[string]string{"xl/worksheets/sheet1.xml": "<worksheet><sheetData><row " + strings.Repeat(`a=">" `, 3<<20) + "/>"}),
		"one record":  []byte("name\n" + strings.Repeat("\"\n\""+strings.Repeat(",", 4990), 2000)),
		"commas":      []byte("name\n" + strings.Repeat(",", 10<<20)),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := Read(src)
		runtime.ReadMemStats(&after)
		if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; !errors.Is(err, ErrUnreadable) || mb > 60 {
			t.Errorf("%s: allocated %d MB, %v", name, mb, err)
		}
	}
}

// tooWide has to agree with the parser about where records end: counting
// too few lets a hostile file through, too many refuses an ordinary one.
func TestTooWideFollowsTheParser(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	for n := range 300_000 {
		comma := []rune{',', ';', '\t'}[n%3]
		runes := []rune("a\"\n \r\u00a0" + strings.Repeat(string(comma), 2))
		b := make([]rune, rnd.IntN(14))
		for i := range b {
			b[i] = runes[rnd.IntN(len(runes))]
		}
		text := string(b)
		r := csv.NewReader(strings.NewReader(text))
		r.Comma, r.FieldsPerRecord, r.LazyQuotes, r.TrimLeadingSpace = comma, -1, true, comma != '\t'
		most := 0
		recs, err := r.ReadAll()
		if err != nil {
			continue
		}
		for _, rec := range recs {
			most = max(most, len(rec)-1)
		}
		if _, got := countFields(text, comma, maxFields); got != most {
			t.Fatalf("%q: counted %d separators in a record, the parser finds %d", text, got, most)
		}
	}
	// Many commas inside descriptions are not columns, and an inch mark
	// doesn't join the lines after it.
	var b strings.Builder
	b.WriteString("name,size,description\n")
	for n := range 9_000 {
		fmt.Fprintf(&b, "Plate %d,12\" wide,\"%s\"\n", n, strings.Repeat("a,", 120))
	}
	if rows, err := Read([]byte(b.String())); err != nil || len(rows) != 9_001 || len(rows[1].Cells) != 3 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
}
