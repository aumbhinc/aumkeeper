package sheetimport

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"path"
	"strconv"
	"strings"
)

const (
	maxXLSX       = 64 << 20  // bytes of XML read from one workbook, uncompressed
	maxXLSXPiece  = 256 << 10 // bytes from the start of one tag to the next
	maxXLSXDepth  = 64        // tags inside each other
	maxXLSXSheets = 10        // worksheets with text that are read
)

var errSheetList = unreadable("the Excel file's list of sheets could not be read. Open it in Excel, save it again and upload the new file")

// NoFormulaValue stands in a cell whose formula has no saved result.
const NoFormulaValue = "#FORMULA!"

var errTooLarge = unreadable("the Excel file is too large. Remove columns you don't need or split it into smaller files")

// readXLSX reads the worksheets that have text. Formulas give their
// saved value; numbers are written without Excel's floating-point noise, so
// 12.5 stays 12.5 and a 13-digit barcode keeps every digit. Each part is
// read as a stream, so a large sheet is never held in memory as XML.
func readXLSX(ctx context.Context, src []byte) ([]Sheet, error) {
	zr, err := zip.NewReader(bytes.NewReader(src), int64(len(src)))
	if err != nil {
		return nil, unreadable("the Excel file could not be opened. If it has a password, remove it and save again")
	}
	book := &workbookFile{ctx: ctx, files: map[string]*zip.File{}, left: maxXLSX}
	for _, f := range zr.File {
		book.files[strings.TrimPrefix(f.Name, "/")] = f
	}
	sheets, err := book.sheetPaths()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	if len(sheets) == 0 {
		return nil, unreadable("the Excel file has no worksheet")
	}
	shared, err := book.sharedStrings()
	if err != nil {
		return nil, err
	}
	if book.formats, err = book.numberFormats(); err != nil {
		return nil, err
	}
	// All sheets share one allowance of rows and text. The first has to
	// fit; a later one that doesn't is only named.
	var out []Sheet
	size, rows := 0, 0
	for _, s := range sheets {
		if len(out) >= maxXLSXSheets {
			out = append(out, Sheet{Name: s.name, Hidden: s.hidden})
			continue
		}
		got, err := book.readSheet(s.path, shared, MaxRows-rows, &size)
		if err != nil && (len(out) == 0 || !errors.Is(err, ErrUnreadable)) {
			return nil, err
		}
		if err != nil {
			got = nil
		}
		if err != nil || len(got) > 0 {
			out = append(out, Sheet{Name: s.name, Rows: got, Hidden: s.hidden})
			rows += len(got)
		}
	}
	if len(out) == 0 {
		return nil, unreadable("the Excel file has no rows")
	}
	return out, nil
}

// workbookFile is an open workbook. left is what may still be read from it,
// all parts together, whatever sizes the file claims.
type workbookFile struct {
	ctx     context.Context
	files   map[string]*zip.File
	left    int64
	formats []numberFormat // by a cell's style
	mac1904 bool           // dates count from 1904
}

func (w *workbookFile) readSheet(name string, shared []string, room int, size *int) ([]Row, error) {
	d, done, err := w.open(name)
	if err != nil {
		return nil, err
	}
	defer done()
	var (
		out             []Row
		cells           []string
		numbers, pct    []bool
		line, col       int
		formula, hidden bool
		typ, style      string
		text            strings.Builder
		inValue         bool
		phonetic, depth int
	)
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, partError(err, "the Excel worksheet could not be read")
		}
		if depth = nesting(depth, tok); depth > maxXLSXDepth {
			return nil, unreadable("the Excel worksheet could not be read")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				line++
				if n, err := strconv.Atoi(attr(t, "r")); err == nil && n > 0 {
					line = n
				}
				cells, numbers, pct, col = nil, nil, nil, -1
				hidden = attr(t, "hidden") == "1" || attr(t, "hidden") == "true"
			case "c":
				col++
				if n, ok := columnIndex(attr(t, "r")); ok {
					col = n
				}
				typ, style, formula = attr(t, "t"), attr(t, "s"), false
				text.Reset()
			case "f":
				formula = true
			case "rPh":
				phonetic++
			case "v", "t":
				inValue = phonetic == 0
			}
		case xml.CharData:
			if inValue {
				if text.Len()+len(t) > maxCell {
					return nil, errTooLarge
				}
				text.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v", "t":
				inValue = false
			case "rPh":
				phonetic--
			case "c":
				if formula && text.Len() == 0 && typ != "str" {
					// The program that wrote the file didn't work it out.
					typ = "e"
					text.WriteString(NoFormulaValue)
				}
				if col < 0 || col >= maxColumns || text.Len() == 0 {
					continue
				}
				for len(cells) <= col {
					cells = append(cells, "")
				}
				cells[col] = cellText(typ, text.String(), shared)
				if typ == "" || typ == "n" {
					if n, err := strconv.Atoi(style); err == nil && n >= 0 && n < len(w.formats) {
						cells[col] = w.formats[n].show(cells[col], w.mac1904)
						if w.formats[n].percent {
							for len(pct) <= col {
								pct = append(pct, false)
							}
							pct[col] = true
						}
					}
					for len(numbers) <= col {
						numbers = append(numbers, false)
					}
					numbers[col] = true
				}
			case "row":
				if row, ok := tidy(cells); ok {
					if len(out) >= room {
						return nil, ErrTooManyRows
					}
					if out, err = add(out, Row{Line: line, Cells: row, Numbers: numbers, Percent: pct, Hidden: hidden}, size); err != nil {
						return nil, err
					}
				}
			case "sheetData":
				return w.fillMerged(d, out, size)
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
	case "inlineStr", "str", "e": // "e" is an error such as #REF!
		return v
	}
	return plainNumber(v)
}

type sheetPath struct {
	name, path string
	hidden     bool
}

// sheetPaths lists the workbook's worksheets in tab order, hidden ones
// last. Without a list of them it is the usual name; a list that can't be
// read is an error, because the usual name could be the wrong tab.
func (w *workbookFile) sheetPaths() ([]sheetPath, error) {
	const list, links, usual = "xl/workbook.xml", "xl/_rels/workbook.xml.rels", "xl/worksheets/sheet1.xml"
	if w.files[list] == nil {
		if w.files[usual] == nil {
			return nil, nil
		}
		return []sheetPath{{path: usual}}, nil
	}
	var book struct {
		Settings struct {
			Date1904 string `xml:"date1904,attr"`
		} `xml:"workbookPr"`
		Sheets []struct {
			Name  string `xml:"name,attr"`
			ID    string `xml:"id,attr"` // r:id, whose namespace depends on the format
			State string `xml:"state,attr"`
		} `xml:"sheets>sheet"`
	}
	var rel struct {
		Items []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	if err := errors.Join(w.decode(list, &book), w.decode(links, &rel)); err != nil {
		return nil, errSheetList
	}
	w.mac1904 = book.Settings.Date1904 == "1" || book.Settings.Date1904 == "true"
	target := map[string]string{}
	for _, r := range rel.Items {
		if strings.HasPrefix(r.Target, "/") {
			target[r.ID] = strings.TrimPrefix(r.Target, "/")
		} else {
			target[r.ID] = path.Join("xl", r.Target)
		}
	}
	var shown, hidden []sheetPath
	for _, s := range book.Sheets {
		p := sheetPath{name: s.Name, path: target[s.ID], hidden: s.State != "" && s.State != "visible"}
		switch {
		case w.files[p.path] == nil:
			return nil, errSheetList
		case s.State == "" || s.State == "visible":
			shown = append(shown, p)
		default:
			hidden = append(hidden, p)
		}
	}
	return append(shown, hidden...), nil
}

// sharedStrings reads the workbook's text table, joining the runs of
// rich-text entries and leaving out phonetic guides.
func (w *workbookFile) sharedStrings() ([]string, error) {
	const name = "xl/sharedStrings.xml"
	if w.files[name] == nil {
		return nil, nil
	}
	d, done, err := w.open(name)
	if err != nil {
		return nil, err
	}
	defer done()
	var out []string
	var b strings.Builder
	inText, phonetic, size, depth := false, 0, 0, 0
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, partError(err, "the Excel text could not be read")
		}
		if depth = nesting(depth, tok); depth > maxXLSXDepth {
			return nil, unreadable("the Excel text could not be read")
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
				if b.Len()+len(t) > maxCell {
					return nil, errTooLarge
				}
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

func nesting(depth int, tok xml.Token) int {
	switch tok.(type) {
	case xml.StartElement:
		return depth + 1
	case xml.EndElement:
		return depth - 1
	}
	return depth
}

// guard passes XML on to the decoder, which holds a whole tag or text in
// memory and has no limits of its own. It stops at a piece that is too long,
// at the workbook's total, and at comments, CDATA and document types, which
// Excel files don't have and which can be of any length.
type guard struct {
	ctx         context.Context
	r           io.Reader
	left        *int64
	piece       int
	last        byte
	instruction bool // inside <? ... ?>
}

func (g *guard) Read(p []byte) (int, error) {
	if err := g.ctx.Err(); err != nil {
		return 0, err
	}
	if *g.left <= 0 {
		return 0, errTooLarge
	}
	if int64(len(p)) > *g.left {
		p = p[:*g.left]
	}
	n, err := g.r.Read(p)
	*g.left -= int64(n)
	for _, c := range p[:n] {
		g.piece++
		switch {
		case g.last == '<' && c == '!' && !g.instruction:
			return 0, unreadable("the Excel file holds something unexpected. Open it in Excel, save it again and upload the new file")
		case g.last == '<' && c == '?':
			g.instruction = true
		case g.instruction:
			if g.last == '?' && c == '>' {
				g.instruction, g.piece = false, 0
			}
		case c == '<': // a ">" can also stand inside a quoted attribute
			g.piece = 0
		}
		g.last = c
		if g.piece > maxXLSXPiece {
			return 0, errTooLarge
		}
	}
	return n, err
}

func (w *workbookFile) open(name string) (*xml.Decoder, func(), error) {
	f := w.files[name]
	if f == nil {
		return nil, nil, unreadable("the Excel file is incomplete")
	}
	rc, err := f.Open()
	if err != nil {
		return nil, nil, unreadable("the Excel file could not be opened")
	}
	return xml.NewDecoder(&guard{ctx: w.ctx, r: rc, left: &w.left}), func() { rc.Close() }, nil
}

// decode reads a small part whole.
func (w *workbookFile) decode(name string, v any) error {
	f := w.files[name]
	if f == nil || f.UncompressedSize64 > 1<<20 {
		return errTooLarge
	}
	d, done, err := w.open(name)
	if err != nil {
		return err
	}
	defer done()
	return d.Decode(v)
}

func partError(err error, message string) error {
	if errors.Is(err, ErrUnreadable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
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
