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
	stdunicode "unicode"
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

// Limits that keep a hostile or broken file from using up memory. MaxRows
// leaves room for title rows above the products.
const (
	MaxRows    = 10_050
	maxColumns = 200
	maxText    = 16 << 20 // bytes of text in all cells together
	maxCell    = 100_000  // bytes of text in one cell of a workbook
	maxFields  = 5000     // separators in one record of a CSV file
)

// Row is one non-blank row and the line (CSV) or row number (xlsx) it
// came from, counted from 1, so a preview can point at the right place.
type Row struct {
	Line  int
	Cells []string
	// Numbers marks, by column, the cells an Excel file stores as numbers.
	// Those have a dot for decimals, whatever the owner's country. nil when
	// there are none.
	Numbers []bool `json:",omitempty"`
}

// Read returns the rows of a CSV file, or of the first worksheet with any
// text in an .xlsx workbook. Cells are trimmed and blank rows are dropped.
func Read(src []byte) ([]Row, error) {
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
	comma := sniffDelimiter(text)
	if n := tooWide(text, comma); n > 0 {
		return nil, unreadable("line %d has too many columns", n)
	}
	r := csv.NewReader(strings.NewReader(text))
	r.Comma = comma
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	// A tab is a space too: trimming would swallow the empty cells of a
	// tab-separated file and move the rest of the row to the left.
	r.TrimLeadingSpace = comma != '\t'
	var out []Row
	size := 0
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
		if len(out) > 0 && swallowed(rec, r.Comma, len(out[0].Cells)) {
			return nil, unreadable("line %d has a quotation mark (\") that is never closed, so the rows after it could not be told apart. Remove it and upload the file again", line)
		}
		if row, ok := tidy(rec); ok {
			if out, err = add(out, Row{Line: line, Cells: row}, &size); err != nil {
				return nil, err
			}
		}
	}
	if len(out) == 0 {
		return nil, unreadable("the file has no rows")
	}
	return out, nil
}

// tooWide returns the line on which a record passes maxFields separators,
// or 0. The parser holds a whole record at once and a record can span many
// lines, so this follows the parser's own rules: a quotation mark opens a
// value only at its start, and closes it only before a separator or the end
// of the line.
func tooWide(text string, comma rune) int {
	line, _ := countFields(text, comma, maxFields)
	return line
}

// countFields returns the line on which a record passes limit separators
// (0 for none) and the most separators seen in one record.
func countFields(text string, comma rune, limit int) (over, most int) {
	fields, line := 0, 1
	quoted, start, skip := false, true, false
	for i, c := range text {
		if c == '\n' {
			line++
		}
		switch {
		case skip:
			skip = false
		case quoted:
			if c != '"' {
				continue
			}
			switch rest := text[i+1:]; {
			case strings.HasPrefix(rest, `"`):
				skip = true
			case rest == "" || rest[0] == '\n' || rest[0] == byte(comma) || strings.HasPrefix(rest, "\r\n"):
				quoted = false
			}
		case c == comma:
			start = true
			fields++
			if most = max(most, fields); fields > limit {
				return line, most
			}
		case c == '\n':
			fields, start = 0, true
		case start && c == '"':
			quoted, start = true, false
		case comma == '\t' || !stdunicode.IsSpace(c): // as TrimLeadingSpace
			start = false
		}
	}
	return 0, most
}

// sniffDelimiter picks the separator that the most of the first lines have
// outside quotes, then the most frequent. Counting lines first keeps the
// commas of "2,99" from winning over the semicolon between two columns.
func sniffDelimiter(text string) rune {
	lines, total := map[rune]int{}, map[rune]int{}
	onLine := map[rune]bool{}
	n, inQuote := 0, false
	for _, c := range text {
		switch {
		case c == '"':
			inQuote = !inQuote
		case inQuote:
		case c == '\n':
			n++
			clear(onLine)
		case c == ',' || c == ';' || c == '\t':
			total[c]++
			if !onLine[c] {
				onLine[c] = true
				lines[c]++
			}
		}
		if n >= 10 {
			break
		}
	}
	best := ','
	for _, c := range []rune{';', '\t'} {
		if lines[c] > lines[best] || lines[c] == lines[best] && total[c] >= total[best] && total[c] > 0 {
			best = c
		}
	}
	return best
}

// swallowed reports whether a cell holds several whole rows, which is what
// an opening quotation mark with no closing one leaves behind.
func swallowed(rec []string, comma rune, columns int) bool {
	if columns < 3 {
		return false
	}
	for _, c := range rec {
		if strings.Count(c, "\n") < 5 {
			continue
		}
		rows := 0
		for line := range strings.SplitSeq(c, "\n") {
			if strings.Count(line, string(comma)) >= columns-1 {
				rows++
			}
		}
		if rows >= 5 {
			return true
		}
	}
	return false
}

// add appends a row, refusing a file past the limits.
func add(rows []Row, r Row, size *int) ([]Row, error) {
	if len(rows) >= MaxRows {
		return nil, unreadable("it has more than 10,000 products. Split it into smaller files")
	}
	for _, c := range r.Cells {
		*size += len(c)
	}
	if *size > maxText {
		return nil, unreadable("it holds too much text. Remove columns you don't need, such as long descriptions, or split it into smaller files")
	}
	return append(rows, r), nil
}

// cellCleaner turns no-break spaces into spaces and drops NUL, which the
// database refuses.
var cellCleaner = strings.NewReplacer("\u00a0", " ", "\x00", "")

// tidy trims each cell, drops trailing empty cells and reports whether any
// text is left.
func tidy(rec []string) ([]string, bool) {
	rec = rec[:min(len(rec), maxColumns)]
	out := make([]string, len(rec))
	last := -1
	for i, c := range rec {
		c = strings.TrimSpace(cellCleaner.Replace(c))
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
