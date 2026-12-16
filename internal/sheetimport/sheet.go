// Package sheetimport reads the spreadsheets shop owners actually have:
// CSV saved by Excel, Numbers, Google Sheets or a point-of-sale export, and
// Excel workbooks (.xlsx). It returns plain rows of trimmed text and leaves
// what the columns mean to the caller.
package sheetimport

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

// ErrUnreadable means the file is not a spreadsheet this package can read.
// The wrapped message says why in words an owner understands.
var ErrUnreadable = errors.New("unreadable spreadsheet")

func unreadable(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrUnreadable}, a...)...)
}

// Read returns the rows of a CSV file or of the first sheet of an .xlsx
// workbook. Cells are trimmed and rows with no text at all are dropped, so
// row numbers are not line numbers; callers that report lines should use
// ReadNumbered.
func Read(src []byte) ([][]string, error) {
	rows, err := ReadNumbered(src)
	if err != nil {
		return nil, err
	}
	out := make([][]string, len(rows))
	for i, r := range rows {
		out[i] = r.Cells
	}
	return out, nil
}

// Row is one non-blank row and the line (CSV) or row number (xlsx) it
// came from, counted from 1, so a preview can point at the right place.
type Row struct {
	Line  int
	Cells []string
}

// ReadNumbered is Read keeping each row's line number.
func ReadNumbered(src []byte) ([]Row, error) {
	switch {
	case len(bytes.TrimSpace(src)) == 0:
		return nil, unreadable("the file is empty")
	case bytes.HasPrefix(src, []byte("PK\x03\x04")):
		return readXLSX(src)
	case bytes.HasPrefix(src, []byte{0xD0, 0xCF, 0x11, 0xE0}):
		return nil, unreadable("this is an older Excel file (.xls). In Excel choose File, Save As, and pick Excel Workbook (.xlsx) or CSV")
	case bytes.HasPrefix(src, []byte("%PDF")):
		return nil, unreadable("this is a PDF. Export the list from your spreadsheet or point-of-sale system as CSV or Excel instead")
	}
	text, err := decodeText(src)
	if err != nil {
		return nil, err
	}
	return readCSV(text)
}

// decodeText turns the bytes of a text file into UTF-8: it removes a byte
// order mark, decodes UTF-16 (Excel's "Unicode Text"), and falls back to
// Windows-1252 (older Excel and most point-of-sale exports) when the file
// is not valid UTF-8.
func decodeText(src []byte) (string, error) {
	switch {
	case bytes.HasPrefix(src, []byte{0xEF, 0xBB, 0xBF}):
		src = src[3:]
	case bytes.HasPrefix(src, []byte{0xFF, 0xFE}), bytes.HasPrefix(src, []byte{0xFE, 0xFF}):
		out, _, err := transform.Bytes(unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder(), src)
		if err != nil {
			return "", unreadable("the text could not be read")
		}
		return string(out), nil
	}
	if bytes.IndexByte(src, 0) >= 0 {
		return "", unreadable("it does not look like a spreadsheet")
	}
	if utf8.Valid(src) {
		return string(src), nil
	}
	out, _, err := transform.Bytes(charmap.Windows1252.NewDecoder(), src)
	if err != nil {
		return "", unreadable("the text could not be read")
	}
	return string(out), nil
}

// readCSV parses text as CSV, choosing comma, semicolon or tab from what
// the first lines use most.
func readCSV(text string) ([]Row, error) {
	r := csv.NewReader(strings.NewReader(text))
	r.Comma = sniffDelimiter(text)
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	r.TrimLeadingSpace = true
	var out []Row
	for {
		rec, err := r.Read()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			var pe *csv.ParseError
			if errors.As(err, &pe) {
				return nil, unreadable("line %d could not be read as CSV", pe.StartLine)
			}
			return nil, unreadable("it could not be read as CSV")
		}
		line, _ := r.FieldPos(0)
		if row, ok := tidy(rec); ok {
			out = append(out, Row{Line: line, Cells: row})
		}
	}
	if len(out) == 0 {
		return nil, unreadable("the file has no rows")
	}
	return out, nil
}

// sniffDelimiter counts separators outside quotes on the first few lines.
func sniffDelimiter(text string) rune {
	counts := map[rune]int{}
	lines, inQuote := 0, false
	for _, c := range text {
		switch {
		case c == '"':
			inQuote = !inQuote
		case inQuote:
		case c == '\n':
			lines++
		case c == ',' || c == ';' || c == '\t':
			counts[c]++
		}
		if lines >= 5 {
			break
		}
	}
	best := ','
	for _, c := range []rune{';', '\t'} {
		if counts[c] > counts[best] {
			best = c
		}
	}
	return best
}

// tidy trims each cell, drops trailing empty cells and reports whether any
// text is left.
func tidy(rec []string) ([]string, bool) {
	out := make([]string, len(rec))
	last := -1
	for i, c := range rec {
		c = strings.TrimSpace(strings.ReplaceAll(c, " ", " "))
		out[i] = c
		if c != "" {
			last = i
		}
	}
	return out[:last+1], last >= 0
}

// NormalizeHeader turns a column heading into a lookup key: lower case,
// separators as single spaces, without notes such as "(USD)", "*" or ":".
// "Product_Name *" and "product name" both become "product name".
func NormalizeHeader(h string) string {
	h = strings.ToLower(h)
	if i := strings.IndexAny(h, "(["); i > 0 {
		h = h[:i]
	}
	var b strings.Builder
	for _, c := range h {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			b.WriteRune(c)
		case c == '#':
			b.WriteString(" number ")
		case c == '&':
			b.WriteString(" and ")
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// FindHeader returns the index of the header row: the first of the first
// ten rows with a cell that names the required column (after
// NormalizeHeader and aliases). Title rows above the header, such as
// "Spring inventory" or an export date, are common.
func FindHeader(rows []Row, aliases map[string]string, required ...string) (int, map[string]int, bool) {
	for i := 0; i < len(rows) && i < 10; i++ {
		cols := Columns(rows[i].Cells, aliases)
		for _, f := range required {
			if _, ok := cols[f]; ok {
				return i, cols, true
			}
		}
	}
	return 0, nil, false
}

// Columns maps each recognised field to its column in header. The first
// column wins when two name the same field.
func Columns(header []string, aliases map[string]string) map[string]int {
	cols := map[string]int{}
	for i, h := range header {
		if field, ok := aliases[NormalizeHeader(h)]; ok {
			if _, dup := cols[field]; !dup {
				cols[field] = i
			}
		}
	}
	return cols
}

// CSV writes rows as UTF-8 comma-separated text with Windows line endings,
// the form that is carried from a preview to its commit.
func CSV(rows [][]string) string {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	w.UseCRLF = true
	_ = w.WriteAll(rows)
	return b.String()
}
