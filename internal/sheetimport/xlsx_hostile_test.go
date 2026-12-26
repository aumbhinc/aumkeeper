package sheetimport

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

// Small files that unpack into a lot of work are refused or read quickly,
// without much memory (#1395).
func TestReadXLSXHostileStyles(t *testing.T) {
	const row = `<worksheet><sheetData><row r="1"><c r="A1" s="1"><v>7</v></c></row></sheetData>`
	const sheet = row + `</worksheet>`
	styles := func(format string, n int) string {
		return `<styleSheet><numFmts><numFmt numFmtId="164" formatCode="` + format + `"/></numFmts><cellXfs>` + strings.Repeat(`<xf numFmtId="164"/>`, n) + `</cellXfs></styleSheet>`
	}
	var many strings.Builder
	for range 3000 {
		many.WriteString(`<c r="A1" s="1"><v>7</v></c>`)
	}
	for name, c := range map[string]struct {
		parts map[string]string
		cell  string // or "" when it is refused
	}{
		"tags inside each other after the rows": {map[string]string{"xl/worksheets/sheet1.xml": row + strings.Repeat("<a>", 1_000_000)}, "7"},
		"and inside the merged cells":           {map[string]string{"xl/worksheets/sheet1.xml": row + "<mergeCells>" + strings.Repeat("<a>", 1_000_000)}, "7"},
		"tags inside each other in the styles":  {map[string]string{"xl/worksheets/sheet1.xml": sheet, "xl/styles.xml": strings.Repeat("<a>", 1_000_000)}, ""},
		"millions of styles":                    {map[string]string{"xl/worksheets/sheet1.xml": sheet, "xl/styles.xml": styles("0", 2_000_000)}, ""},
		"a long format in many styles":          {map[string]string{"xl/worksheets/sheet1.xml": sheet, "xl/styles.xml": styles(strings.Repeat("0.", 100_000), 2000)}, "7"},
		"a long format of zeros":                {map[string]string{"xl/worksheets/sheet1.xml": strings.Replace(sheet, `<c r="A1" s="1"><v>7</v></c>`, many.String(), 1), "xl/styles.xml": styles(strings.Repeat("0", 200_000), 2)}, "7"},
	} {
		src := workbook(t, c.parts)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		rows, err := one(src)
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if c.cell == "" && err == nil || c.cell != "" && (err != nil || rows[0].Cells[0] != c.cell) {
			t.Errorf("%s: %v %v", name, rows, err)
		}
		mb := (after.TotalAlloc - before.TotalAlloc) >> 20
		if took > 10*time.Second || mb > 400 {
			t.Errorf("%s: %v and %d MB for a file of %d KB", name, took, mb, len(src)>>10)
		}
	}
}
