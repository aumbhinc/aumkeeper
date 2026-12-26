package sheetimport

import (
	"encoding/xml"
	"errors"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// What Excel shows can differ from what it stores, and the owner knows only
// what is shown: 00123 is stored as 123, 4-Mar as 46085, and a cell merged
// over several rows only in the first.

// numberFormat is how a style shows a number. The zero value shows it as is.
type numberFormat struct {
	zeros   string // "00000" or "000-000": digits fill it from the right
	date    bool
	percent bool // 0.5 is shown as 50%
}

var (
	zeroFormat = regexp.MustCompile(`^0[0 -]*0$`)
	notDigits  = regexp.MustCompile(`"[^"]*"|\[[^\]]*\]|\\.|_.|\*.|(?i:general)`)
	dateLetter = regexp.MustCompile(`(?i)[ymdhs]`)
)

func formatOf(id int, code string) numberFormat {
	if code == "" {
		return numberFormat{date: id >= 14 && id <= 22 || id >= 27 && id <= 36 || id >= 45 && id <= 47 || id >= 50 && id <= 58, percent: id == 9 || id == 10}
	}
	code, _, _ = strings.Cut(code, ";")
	if z := strings.ReplaceAll(code, `\`, ""); zeroFormat.MatchString(z) {
		return numberFormat{zeros: z}
	}
	plain := notDigits.ReplaceAllString(code, "")
	return numberFormat{date: dateLetter.MatchString(plain), percent: strings.Contains(plain, "%")}
}

// show is a stored number v as Excel shows it.
func (f numberFormat) show(v string, mac1904 bool) string {
	switch {
	case f.zeros != "" && v != "" && strings.Trim(v, "0123456789") == "":
		out, left := []byte(f.zeros), v
		for i := len(out) - 1; i >= 0; i-- {
			if out[i] == '0' && left != "" {
				out[i], left = left[len(left)-1], left[:len(left)-1]
			}
		}
		return left + string(out)
	case f.date:
		days, err := strconv.ParseFloat(v, 64)
		if err != nil || days < 0 || days > 2_958_465 { // the year 9999
			return v
		}
		if days < 1 {
			// To the second: 00:30 is stored as 0.0208333333333333, a hair
			// under half an hour.
			return time.Time{}.Add(time.Duration(math.Round(days*86400)) * time.Second).Format("15:04")
		}
		from := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
		if mac1904 {
			from = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
		}
		return from.AddDate(0, 0, int(days)).Format(time.DateOnly)
	}
	return v
}

// Excel's own limits are 65,490 styles and 255 characters for a format.
const (
	maxStyles     = 65_536
	maxFormatCode = 255
)

// numberFormats reads how each cell style shows numbers.
func (w *workbookFile) numberFormats() ([]numberFormat, error) {
	const name = "xl/styles.xml"
	if w.files[name] == nil {
		return nil, nil
	}
	d, done, err := w.open(name)
	if err != nil {
		return nil, err
	}
	defer done()
	var out []numberFormat
	codes := map[int]string{}
	formats := map[int]numberFormat{} // each is worked out once
	cells, depth := false, 0
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, partError(err, "the Excel file's styles could not be read. Open it in Excel, save it again and upload the new file")
		}
		if depth = nesting(depth, tok); depth > maxXLSXDepth || len(out) >= maxStyles || len(codes) >= maxStyles {
			return nil, unreadable("the Excel file has more styles than Excel allows. Copy the list into a new workbook and upload that")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "numFmt":
				if code := attr(t, "formatCode"); len(code) <= maxFormatCode {
					id, _ := strconv.Atoi(attr(t, "numFmtId"))
					codes[id] = code
				}
			case "cellXfs":
				cells = true
			case "xf":
				if !cells {
					continue
				}
				id, _ := strconv.Atoi(attr(t, "numFmtId"))
				f, known := formats[id]
				if !known {
					f = formatOf(id, codes[id])
					formats[id] = f
				}
				out = append(out, f)
			}
		case xml.EndElement:
			if t.Name.Local == "cellXfs" {
				return out, nil
			}
		}
	}
}

// maxMerged is how many merged cells of a sheet are looked at.
const maxMerged = 10_000

// beforeMerged are the parts of a worksheet between its rows and its merged
// cells. Nothing after them is read.
var beforeMerged = map[string]bool{"sheetCalcPr": true, "sheetProtection": true, "protectedRanges": true, "scenarios": true, "autoFilter": true, "sortState": true, "dataConsolidate": true, "customSheetViews": true, "mergeCells": true}

// fillMerged repeats the words of a cell merged down a column in each of its
// rows, such as a category beside its products. Numbers are not repeated:
// one stock figure for three rows is not three times that stock. d stands
// after the rows. They are complete, so whatever is wrong with the rest of
// the sheet only ends the filling.
func (w *workbookFile) fillMerged(d *xml.Decoder, rows []Row, size *int) ([]Row, error) {
	depth := 1 // inside the worksheet
	for n := 0; n < maxMerged; {
		tok, err := d.Token()
		if w.ctx.Err() != nil {
			return nil, w.ctx.Err()
		}
		if err != nil {
			return rows, nil
		}
		t, start := tok.(xml.StartElement)
		if depth = nesting(depth, tok); depth < 1 || depth > maxXLSXDepth || start && depth == 2 && !beforeMerged[t.Name.Local] {
			return rows, nil
		}
		if end, ok := tok.(xml.EndElement); ok && end.Name.Local == "mergeCells" {
			return rows, nil
		}
		if !start || t.Name.Local != "mergeCell" {
			continue
		}
		n++
		from, to, _ := strings.Cut(attr(t, "ref"), ":")
		col, ok := columnIndex(from)
		if other, ok2 := columnIndex(to); !ok || !ok2 || other != col || col >= maxColumns {
			continue
		}
		first, _ := strconv.Atoi(strings.TrimLeft(from, "ABCDEFGHIJKLMNOPQRSTUVWXYZ"))
		last, _ := strconv.Atoi(strings.TrimLeft(to, "ABCDEFGHIJKLMNOPQRSTUVWXYZ"))
		at := sort.Search(len(rows), func(i int) bool { return rows[i].Line >= first })
		if at == len(rows) || rows[at].Line != first || col >= len(rows[at].Cells) || !strings.ContainsFunc(rows[at].Cells[col], unicode.IsLetter) {
			continue
		}
		v := rows[at].Cells[col]
		for at++; at < len(rows) && rows[at].Line <= last; at++ {
			for len(rows[at].Cells) <= col {
				rows[at].Cells = append(rows[at].Cells, "")
			}
			if rows[at].Cells[col] == "" {
				rows[at].Cells[col] = v
				if *size += len(v); *size > maxText {
					return nil, errTooLarge
				}
			}
		}
	}
	return rows, nil
}
