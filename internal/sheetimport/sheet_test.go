package sheetimport

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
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

// one reads a file that has a single sheet with text.
func one(src []byte) ([]Row, error) {
	sheets, err := Read(src)
	if err != nil {
		return nil, err
	}
	return sheets[0].Rows, nil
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
	rows, err := one(src)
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
		rows, err := one([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		if got, want := show(rows), `1:["name" "cost" "price" "stock"] 2:["Tea" "" "5.00" "12"] 3:["" "" "" "7"] 4:["Mug" "1"]`; got != want {
			t.Errorf("%q:\ngot  %s\nwant %s", sep, got, want)
		}
	}
}

func TestReadUTF16(t *testing.T) {
	rows, err := one([]byte("\xff\xfeN\x00a\x00m\x00e\x00\t\x00Q\x00\n\x00T\x00e\x00a\x00\t\x002\x00\n\x00"))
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
		"open quotes": []byte("name\n" + strings.Repeat("\"\"\"\",", 2<<20)),
		"quote runs":  []byte("name,a\n" + strings.Repeat("\"\"\",", 2<<20) + "x"),
		"commas":      []byte("name\n" + strings.Repeat(",", 10<<20)),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		began := time.Now()
		_, err := Read(src)
		runtime.ReadMemStats(&after)
		// The text files are odd, not refused: they only have to be cheap.
		if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 100 || time.Since(began) > 20*time.Second || err != nil && !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: allocated %d MB in %v, %v", name, mb, time.Since(began), err)
		}
	}
}

// Whatever encoding/csv accepts without LazyQuotes means the same here, for
// every separator, and what it refuses never swallows a line.
func TestReadCSVAgreesWithTheStandard(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	agreed := 0
	for n := range 150_000 {
		comma := []rune{',', ';', '\t'}[n%3]
		runes := []rune("ab\"\n " + strings.Repeat(string(comma), 3))
		// The first line settles the separator.
		b := []rune(strings.Repeat("h"+string(comma), 9) + "h\n")
		for range rnd.IntN(16) {
			b = append(b, runes[rnd.IntN(len(runes))])
		}
		text := string(b)
		r := csv.NewReader(strings.NewReader(text))
		r.Comma, r.FieldsPerRecord = comma, -1
		want, err := r.ReadAll()
		if err != nil {
			continue
		}
		agreed++
		var kept [][]string
		var widths []int
		for _, rec := range want {
			if row, ok := tidy(rec); ok {
				kept, widths = append(kept, row), append(widths, len(rec))
			}
		}
		rows, err := readCSV(text)
		if err != nil || len(rows) != len(kept) {
			t.Fatalf("%q: %d rows, want %d, %v", text, len(rows), len(kept), err)
		}
		for i := range rows {
			if !slices.Equal(rows[i].Cells, kept[i]) || rows[i].Width != widths[i] {
				t.Fatalf("%q: row %d is %q (%d), want %q (%d)", text, i, rows[i].Cells, rows[i].Width, kept[i], widths[i])
			}
		}
	}
	if agreed < 25_000 {
		t.Fatalf("only %d texts compared", agreed)
	}
}

func TestReadCSVQuotes(t *testing.T) {
	for src, want := range map[string]string{
		"name,size\nPlate,12\"\n\"Pipe 3\"\"\",\"two\nlines\"\nEnd,1": `1:["name" "size"] 2:["Plate" "12\""] 3:["Pipe 3\"" "two\nlines"] 5:["End" "1"]`,
		"name,price\rTea,1\rMug,2\r":                                  `1:["name" "price"] 2:["Tea" "1"] 3:["Mug" "2"]`,
		"name,price\rTea,1\r\n":                                       `1:["name" "price"] 2:["Tea" "1"]`,
		"name,price\n\"Mug\" ,1\n":                                    `1:["name" "price"] 2:["Mug" "1"]`,
		"name,upc\nTea,=\"0123\"\nMug,\"=\"\"0456\"\"\"\n":            `1:["name" "upc"] 2:["Tea" "0123"] 3:["Mug" "0456"]`,
		"name,price\r\nTea,1\r\n":                                     `1:["name" "price"] 2:["Tea" "1"]`,
	} {
		rows, err := one([]byte(src))
		if got := show(rows); err != nil || got != want {
			t.Errorf("%q:\ngot  %s, %v\nwant %s", src, got, err, want)
		}
	}
	// A value whose quotation marks don't add up is refused, by line.
	for src, line := range map[string]string{
		"name,price,stock\n\"Old Time\" Soda,3,5\nTea,2,1\n":      "line 2 ",
		"name,price\nTea,1\n\"Mug,2\nEnd,1\n":                     "line 3 ",
		"name,price\n\"two\nlines\",1\n\"Soft \"warm\" tea\",2\n": "line 4 ",
		"name\n\"": "line 2 ",
	} {
		if rows, err := one([]byte(src)); !errors.Is(err, ErrUnreadable) || !strings.Contains(err.Error(), line) {
			t.Errorf("%q: %s, %v", src, show(rows), err)
		}
	}
	// Joined tells a value that swallowed rows from a long description.
	rows, err := one([]byte("a,b,c,d\nTea,\"Drinks,2,1\nPlate,Cups,3,4\nBowl,Dish 12\",5,6\nMug,1,\"red, blue\nand green, too\",2\n"))
	if err != nil || rows[1].Joined != 3 || rows[2].Joined != 2 {
		t.Errorf("%+v %v", rows, err)
	}
	// Many commas inside descriptions are not columns.
	var b strings.Builder
	b.WriteString("name,size,description\n")
	for n := range 9_000 {
		fmt.Fprintf(&b, "Plate %d,12\" wide,\"%s\"\n", n, strings.Repeat("a,", 120))
	}
	if rows, err := one([]byte(b.String())); err != nil || len(rows) != 9_001 || len(rows[1].Cells) != 3 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
}

// A workbook's sheets, in both of the formats Excel writes.
func TestReadNamesEverySheet(t *testing.T) {
	for _, ns := range []string{"http://schemas.openxmlformats.org/officeDocument/2006/relationships", "http://purl.oclc.org/ooxml/officeDocument/relationships"} {
		sheet := func(v string) string {
			return `<worksheet><sheetData><row><c t="inlineStr"><is><t>` + v + `</t></is></c><c><f>A1*2</f></c></row></sheetData></worksheet>`
		}
		sheets, err := Read(workbook(t, map[string]string{
			"xl/workbook.xml":            `<workbook xmlns:r="` + ns + `"><sheets><sheet name="Drinks" sheetId="7" r:id="b"/><sheet name="Snacks" sheetId="1" r:id="a"/><sheet name="Empty" sheetId="2" r:id="c"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="a" Target="worksheets/sheet1.xml"/><Relationship Id="b" Target="worksheets/sheet2.xml"/><Relationship Id="c" Target="worksheets/sheet3.xml"/></Relationships>`,
			"xl/worksheets/sheet1.xml":   sheet("chips"), "xl/worksheets/sheet2.xml": sheet("cola"), "xl/worksheets/sheet3.xml": "<worksheet/>",
		}))
		if err != nil || len(sheets) != 2 || sheets[0].Name != "Drinks" || sheets[1].Name != "Snacks" ||
			show(sheets[0].Rows) != `1:["cola" "#FORMULA!"]` {
			t.Fatalf("%+v %v", sheets, err)
		}
	}
}

// Very many columns in very many rows take memory even when they are empty.
func TestReadRefusesTooManyCells(t *testing.T) {
	line := strings.Repeat(",", maxColumns-1) + "x\n"
	rows := maxCells/maxColumns + 1
	if _, err := Read([]byte(strings.Repeat(line, rows))); !errors.Is(err, ErrUnreadable) || !strings.Contains(err.Error(), "too many columns") {
		t.Fatal(err)
	}
	if got, err := one([]byte(strings.Repeat(line, rows-1))); err != nil || len(got) != rows-1 {
		t.Fatalf("%d rows, %v", len(got), err)
	}
}

func TestWeightIsWhatAWorkbookUnpacksTo(t *testing.T) {
	book := workbook(t, map[string]string{"xl/worksheets/sheet1.xml": strings.Repeat(" ", 5<<20)})
	for name, c := range map[string]struct {
		src      []byte
		min, max int64
	}{
		"csv":      {[]byte("name\nTea\n"), 9, 9},
		"workbook": {book, 5 << 20, 5<<20 + 1<<20},
		"tiny":     {[]byte("a"), 1, 1},
	} {
		if w, err := Weight(bytes.NewReader(c.src), int64(len(c.src))); err != nil || w < c.min || w > c.max {
			t.Errorf("%s: %d %v", name, w, err)
		}
	}
}

// A zip of a few megabytes can list hundreds of thousands of empty parts,
// and say at its end that there are only a few.
func TestWorkbookWithTooManyPartsIsRefusedCheaply(t *testing.T) {
	parts := map[string]string{"xl/worksheets/sheet1.xml": "<worksheet><sheetData><row><c><v>1</v></c></row></sheetData></worksheet>"}
	for n := range maxXLSXParts - 1 {
		parts[fmt.Sprintf("m/%d", n)] = ""
	}
	if _, err := Read(workbook(t, parts)); err != nil {
		t.Fatalf("%d parts: %v", len(parts), err)
	}
	parts["one more"] = ""
	if _, err := Read(workbook(t, parts)); !errors.Is(err, ErrUnreadable) || !strings.Contains(err.Error(), "too many parts") {
		t.Fatalf("%d parts: %v", len(parts), err)
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for n := range 200_000 {
		if _, err := z.CreateRaw(&zip.FileHeader{Name: strconv.Itoa(n)}); err != nil {
			t.Fatal(err)
		}
	}
	z.Close()
	honest := b.Bytes()
	lying := bytes.Clone(honest)
	end := bytes.LastIndex(lying, []byte("PK\x05\x06"))
	copy(lying[end+8:], []byte{1, 0, 1, 0}) // one part
	for name, src := range map[string][]byte{"honest": honest, "lying": lying} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := Weight(bytes.NewReader(src), int64(len(src)))
		_, readErr := Read(src)
		runtime.ReadMemStats(&after)
		if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 2 || !errors.Is(err, ErrUnreadable) || !errors.Is(readErr, ErrUnreadable) {
			t.Errorf("%s, %d MB: allocated %d MB, %v, %v", name, len(src)>>20, mb, err, readErr)
		}
	}
}
