package sheetimport

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"path"
	"strconv"
	"strings"
)

const (
	maxXLSXPart   = 64 << 20 // bytes of any one XML part, uncompressed
	maxXLSXSheets = 10       // worksheets looked at for one with text
)

var errTooLarge = unreadable("the Excel file is too large. Remove columns you don't need or split it into smaller files")

// readXLSX reads the first worksheet that has text. Formulas give their
// saved value; numbers are written without Excel's floating-point noise, so
// 12.5 stays 12.5 and a 13-digit barcode keeps every digit. Each part is
// read as a stream, so a large sheet is never held in memory as XML.
func readXLSX(src []byte) ([]Row, error) {
	zr, err := zip.NewReader(bytes.NewReader(src), int64(len(src)))
	if err != nil {
		return nil, unreadable("the Excel file could not be opened. If it has a password, remove it and save again")
	}
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[strings.TrimPrefix(f.Name, "/")] = f
	}
	sheets := sheetPaths(files)
	if len(sheets) == 0 {
		return nil, unreadable("the Excel file has no worksheet")
	}
	shared, err := sharedStrings(files["xl/sharedStrings.xml"])
	if err != nil {
		return nil, err
	}
	for _, s := range sheets[:min(len(sheets), maxXLSXSheets)] {
		rows, err := readSheet(files[s], shared)
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			return rows, nil
		}
	}
	return nil, unreadable("the Excel file has no rows")
}

func readSheet(f *zip.File, shared []string) ([]Row, error) {
	d, done, err := openPart(f)
	if err != nil {
		return nil, err
	}
	defer done()
	var (
		out             []Row
		cells           []string
		line, col, size int
		typ             string
		text            strings.Builder
		inValue         bool
		phonetic        int
	)
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, partError(err, "the Excel worksheet could not be read")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				line++
				if n, err := strconv.Atoi(attr(t, "r")); err == nil && n > 0 {
					line = n
				}
				cells, col = nil, -1
			case "c":
				col++
				if n, ok := columnIndex(attr(t, "r")); ok {
					col = n
				}
				typ = attr(t, "t")
				text.Reset()
			case "rPh":
				phonetic++
			case "v", "t":
				inValue = phonetic == 0
			}
		case xml.CharData:
			if inValue {
				text.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v", "t":
				inValue = false
			case "rPh":
				phonetic--
			case "c":
				if col < 0 || col >= maxColumns || text.Len() == 0 {
					continue
				}
				for len(cells) <= col {
					cells = append(cells, "")
				}
				cells[col] = cellText(typ, text.String(), shared)
			case "row":
				if row, ok := tidy(cells); ok {
					if out, err = add(out, Row{Line: line, Cells: row}, &size); err != nil {
						return nil, err
					}
				}
			case "sheetData":
				return out, nil
			}
		}
	}
}

func cellText(typ, v string, shared []string) string {
	switch typ {
	case "s":
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n < len(shared) {
			return shared[n]
		}
		return ""
	case "b":
		return map[string]string{"1": "TRUE", "0": "FALSE"}[v]
	case "e": // #N/A, #REF!: no value
		return ""
	case "inlineStr", "str":
		return v
	}
	return plainNumber(v)
}

// sheetPaths lists the workbook's worksheets in tab order, hidden ones
// last, falling back to the usual name.
func sheetPaths(files map[string]*zip.File) []string {
	var book struct {
		Sheets []struct {
			ID    string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
			State string `xml:"state,attr"`
		} `xml:"sheets>sheet"`
	}
	var rel struct {
		Items []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	var shown, hidden []string
	if decodePart(files["xl/workbook.xml"], &book) == nil && decodePart(files["xl/_rels/workbook.xml.rels"], &rel) == nil {
		target := map[string]string{}
		for _, r := range rel.Items {
			if strings.HasPrefix(r.Target, "/") {
				target[r.ID] = strings.TrimPrefix(r.Target, "/")
			} else {
				target[r.ID] = path.Join("xl", r.Target)
			}
		}
		for _, s := range book.Sheets {
			switch p := target[s.ID]; {
			case files[p] == nil:
			case s.State == "" || s.State == "visible":
				shown = append(shown, p)
			default:
				hidden = append(hidden, p)
			}
		}
	}
	if out := append(shown, hidden...); len(out) > 0 {
		return out
	}
	if files["xl/worksheets/sheet1.xml"] != nil {
		return []string{"xl/worksheets/sheet1.xml"}
	}
	return nil
}

// sharedStrings reads the workbook's text table, joining the runs of
// rich-text entries and leaving out phonetic guides.
func sharedStrings(f *zip.File) ([]string, error) {
	if f == nil {
		return nil, nil
	}
	d, done, err := openPart(f)
	if err != nil {
		return nil, err
	}
	defer done()
	var out []string
	var b strings.Builder
	inText, phonetic, size := false, 0, 0
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, partError(err, "the Excel text could not be read")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				b.Reset()
			case "t":
				inText = phonetic == 0
			case "rPh":
				phonetic++
			}
		case xml.CharData:
			if inText {
				b.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "rPh":
				phonetic--
			case "si":
				if size += b.Len() + 16; size > 2*maxText {
					return nil, errTooLarge
				}
				out = append(out, b.String())
			}
		}
	}
}

func attr(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name && a.Name.Space == "" {
			return a.Value
		}
	}
	return ""
}

// cappedReader fails once more than n bytes are read, whatever size the
// file claims to be.
type cappedReader struct {
	r io.Reader
	n int64
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.n <= 0 {
		return 0, errTooLarge
	}
	if int64(len(p)) > c.n {
		p = p[:c.n]
	}
	n, err := c.r.Read(p)
	c.n -= int64(n)
	return n, err
}

func openPart(f *zip.File) (*xml.Decoder, func(), error) {
	if f == nil {
		return nil, nil, unreadable("the Excel file is incomplete")
	}
	rc, err := f.Open()
	if err != nil {
		return nil, nil, unreadable("the Excel file could not be opened")
	}
	return xml.NewDecoder(&cappedReader{rc, maxXLSXPart}), func() { rc.Close() }, nil
}

func decodePart(f *zip.File, v any) error {
	d, done, err := openPart(f)
	if err != nil {
		return err
	}
	defer done()
	return d.Decode(v)
}

func partError(err error, message string) error {
	if errors.Is(err, ErrUnreadable) {
		return err
	}
	return unreadable("%s", message)
}

// columnIndex turns a cell reference such as "C12" into 2.
func columnIndex(ref string) (int, bool) {
	n, i := 0, 0
	for ; i < len(ref) && ref[i] >= 'A' && ref[i] <= 'Z'; i++ {
		if n = n*26 + int(ref[i]-'A'+1); n > 16384 {
			return 0, false
		}
	}
	return n - 1, i > 0
}

// plainNumber writes a stored number the way a person would type it:
// 12.5 not 12.499999999999998, 123456789012 not 1.23456789012E+11.
func plainNumber(v string) string {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return v
	}
	if f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatFloat(f, 'f', 0, 64)
	}
	// Fifteen significant digits is what Excel itself shows.
	r, _ := strconv.ParseFloat(strconv.FormatFloat(f, 'g', 15, 64), 64)
	return strconv.FormatFloat(r, 'f', -1, 64)
}
