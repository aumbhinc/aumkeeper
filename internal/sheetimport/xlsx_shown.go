package sheetimport

import (
	"encoding/xml"
	"errors"
	"io"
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
	zeros string // "00000" or "000-000": digits fill it from the right
	date  bool
}

var (
	zeroFormat = regexp.MustCompile(`^0[0 -]*0$`)
	notDigits  = regexp.MustCompile(`"[^"]*"|\[[^\]]*\]|\\.|_.|\*.|(?i:general)`)
	dateLetter = regexp.MustCompile(`(?i)[ymdhs]`)
)

func formatOf(id int, code string) numberFormat {
	if code == "" {
		return numberFormat{date: id >= 14 && id <= 22 || id >= 27 && id <= 36 || id >= 45 && id <= 47 || id >= 50 && id <= 58}
	}
	code, _, _ = strings.Cut(code, ";")
	if z := strings.ReplaceAll(code, `\`, ""); zeroFormat.MatchString(z) {
		return numberFormat{zeros: z}
	}
	return numberFormat{date: dateLetter.MatchString(notDigits.ReplaceAllString(code, ""))}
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
			return time.Time{}.Add(time.Duration(days * float64(24*time.Hour))).Format("15:04")
		}
		from := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
		if mac1904 {
			from = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
		}
		return from.AddDate(0, 0, int(days)).Format(time.DateOnly)
	}
	return v
}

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
	cells, depth := false, 0
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if depth = nesting(depth, tok); err != nil || depth > maxXLSXDepth {
			return nil, partError(err, "the Excel file's styles could not be read. Open it in Excel, save it again and upload the new file")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			id, _ := strconv.Atoi(attr(t, "numFmtId"))
			switch t.Name.Local {
			case "numFmt":
				codes[id] = attr(t, "formatCode")
			case "cellXfs":
				cells = true
			case "xf":
				if cells {
					out = append(out, formatOf(id, codes[id]))
				}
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

// fillMerged repeats the words of a cell merged down a column in each of its
// rows, such as a category beside its products. Numbers are not repeated:
// one stock figure for three rows is not three times that stock. d stands
// after the rows.
func (w *workbookFile) fillMerged(d *xml.Decoder, rows []Row, size *int) ([]Row, error) {
	for n := 0; n < maxMerged; {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, partError(err, "the Excel worksheet could not be read")
		}
		if end, ok := tok.(xml.EndElement); ok && (end.Name.Local == "mergeCells" || end.Name.Local == "worksheet") {
			break
		}
		t, ok := tok.(xml.StartElement)
		if !ok || t.Name.Local != "mergeCell" {
			if ok && (t.Name.Local == "conditionalFormatting" || t.Name.Local == "dataValidations" || t.Name.Local == "pageMargins") {
				break // these come after the merged cells
			}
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
