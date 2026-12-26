// Package sheetimport reads the spreadsheets shop owners actually have:
// CSV saved by Excel, Numbers, Google Sheets or a point-of-sale export, and
// Excel workbooks (.xlsx). It returns plain rows of trimmed text and leaves
// what the columns mean to the caller.
package sheetimport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

// Limits that keep a hostile or broken file from using up memory. MaxRows
// leaves room for title rows above the products.
const (
	MaxRows    = 10_050
	maxColumns = 200
	maxText    = 16 << 20 // bytes of text in all cells together
	maxCell    = 100_000  // bytes of text in one cell of a workbook
)

// Row is one non-blank row and the line (CSV) or row number (xlsx) it
// came from, counted from 1, so a preview can point at the right place.
type Row struct {
	Line  int
	Cells []string
	// Width is how many cells a line of a CSV file has, empty ones at its
	// end included; 0 for a workbook, whose cells can't move.
	Width int `json:",omitempty"`
	// Joined is for a row with a value on several lines: how many
	// separators its first and last line both have at least. As many as a
	// whole row has means that a stray quotation mark joined whole rows.
	Joined int `json:",omitempty"`
	// Numbers marks, by column, the cells an Excel file stores as numbers.
	// Those have a dot for decimals, whatever the owner's country. nil when
	// there are none.
	Numbers []bool `json:",omitempty"`
	// Percent marks, by column, the numbers Excel shows as a percentage:
	// 50% is stored, and read, as 0.5. nil when there are none.
	Percent []bool `json:",omitempty"`
	// Hidden is a row the owner hid or filtered out in Excel.
	Hidden bool `json:",omitempty"`
}

// Sheet is one worksheet, or a whole CSV file.
type Sheet struct {
	Name   string // "" for a CSV file
	Rows   []Row  // nil when there was no room left to read it
	Hidden bool   // the owner hid this worksheet in Excel
}

// Read returns the worksheets with any text of an .xlsx workbook, in tab
// order with hidden ones last, or a CSV file as one sheet. Cells are trimmed
// and blank rows are dropped.
func Read(src []byte) ([]Sheet, error) {
	return ReadContext(context.Background(), src)
}

// ReadContext is Read that stops when ctx ends.
func ReadContext(ctx context.Context, src []byte) ([]Sheet, error) {
	switch {
	case len(bytes.TrimSpace(src)) == 0:
		return nil, unreadable("the file is empty")
	case bytes.HasPrefix(src, []byte("PK\x03\x04")):
		return readXLSX(ctx, src)
	case bytes.HasPrefix(src, []byte{0xD0, 0xCF, 0x11, 0xE0}):
		return nil, unreadable("this is an older Excel file (.xls). In Excel choose File, Save As, and pick Excel Workbook (.xlsx) or CSV")
	case bytes.HasPrefix(src, []byte("%PDF")):
		return nil, unreadable("this is a PDF. Export the list from your spreadsheet or point-of-sale system as CSV or Excel instead")
	}
	text, err := decodeText(src)
	if err != nil {
		return nil, err
	}
	rows, err := readCSV(ctx, text)
	if err != nil {
		return nil, err
	}
	return []Sheet{{Rows: rows}}, nil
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
	out, _, err := transform.Bytes(codePage(src).NewDecoder(), src)
	if err != nil {
		return "", unreadable("the text could not be read")
	}
	return string(out), nil
}

// codePage picks the character set of text that isn't Unicode. Excel's "CSV
// (Macintosh)" and "CSV (MS-DOS)" have accents of their own: read as Windows
// text, "Café" becomes "CafŽ" or "Caf‚". Only Mac files end lines with a
// carriage return alone. Otherwise a letter is followed by a mark that no
// Windows text has there.
func codePage(src []byte) *charmap.Charmap {
	lone := bytes.Count(src, []byte("\r")) - bytes.Count(src, []byte("\r\n"))
	if lone > 0 && !bytes.Contains(src, []byte("\n")) {
		return charmap.Macintosh
	}
	lower := func(c byte) bool { return c >= 'a' && c <= 'z' }
	// Windows has its accents from 0xC0 up, where the others have none.
	for i := 1; i < len(src); i++ {
		if src[i] >= 0xC0 && lower(src[i-1]) {
			return charmap.Windows1252
		}
	}
	for i := 1; i < len(src); i++ {
		switch c := src[i]; {
		case !lower(src[i-1]):
		case c == 0x8E: // é on a Mac, Ž in Windows
			return charmap.Macintosh
		case c == 0x82, // é in MS-DOS, a low quotation mark in Windows
			i+1 < len(src) && lower(src[i+1]) && (c >= 0x83 && c <= 0x84 || c >= 0x87 && c <= 0x8B || c == 0xA4):
			return charmap.CodePage437
		}
	}
	return charmap.Windows1252
}

// readCSV splits text into rows, choosing comma, semicolon or tab from what
// the first lines use most.
//
// A value that starts with a quotation mark has to end with one, right
// before a separator or the end of the line, with any mark inside it
// doubled. Anything else is refused: whatever is read from there on would be
// a guess. A mark later in an unquoted value, as in 12" plate, is text.
func readCSV(ctx context.Context, text string) ([]Row, error) {
	// Old Mac files end lines with a carriage return alone.
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
	comma := byte(sniffDelimiter(text))
	var out []Row
	size, line := 0, 1
	for i := 0; i < len(text); {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		start, width := line, 0
		var cells []string
		var inner []innerLines
		for more := true; more; width++ {
			value, n, ok := csvValue(text[i:], comma)
			if !ok {
				return nil, unreadable("line %d has a quotation mark (\") that is not closed properly, so the values after it can't be told apart. Remove it, or open your original list and save it as an Excel file (.xlsx)", line)
			}
			if first, rest, many := strings.Cut(value, "\n"); many {
				line += strings.Count(value, "\n")
				last := rest[strings.LastIndexByte(rest, '\n')+1:]
				inner = append(inner, innerLines{width, strings.Count(first, string(comma)), strings.Count(last, string(comma))})
			}
			i += n
			if width < maxColumns {
				cells = append(cells, value)
			}
			more = i < len(text) && text[i] == comma
			if i < len(text) { // step over the separator or the line's end
				if text[i] == '\n' {
					line++
				}
				i++
			}
			if more && i == len(text) { // the file ends with a separator
				width += 2 // this value and an empty one
				break
			}
		}
		joined := 0
		for _, v := range inner {
			joined = max(joined, min(v.at+v.first, v.last+width-1-v.at))
		}
		if row, ok := tidy(cells); ok {
			var err error
			if out, err = add(out, Row{Line: start, Cells: row, Width: width, Joined: joined}, &size); err != nil {
				return nil, err
			}
		}
	}
	if len(out) == 0 {
		return nil, unreadable("the file has no rows")
	}
	return out, nil
}

// innerLines counts the separators in the first and last line of a value on
// several lines, the row's value number at.
type innerLines struct{ at, first, last int }

// csvValue reads the value at the start of s. n is its length in s, up to
// the separator, line end or end of s after it. ok is false for a quoted
// value that isn't closed properly.
func csvValue(s string, comma byte) (value string, n int, ok bool) {
	lead := 0
	for lead < len(s) && s[lead] == ' ' {
		lead++
	}
	if lead == len(s) || s[lead] != '"' {
		for n < len(s) && s[n] != comma && s[n] != '\n' {
			n++
		}
		return s[:n], n, true
	}
	var b strings.Builder
	for i := lead + 1; i < len(s); {
		j := strings.IndexByte(s[i:], '"')
		if j < 0 {
			return "", 0, false
		}
		b.WriteString(s[i : i+j])
		i += j + 1
		if i < len(s) && s[i] == '"' {
			b.WriteByte('"')
			i++
			continue
		}
		for i < len(s) && s[i] == ' ' {
			i++
		}
		return b.String(), i, i == len(s) || s[i] == comma || s[i] == '\n'
	}
	return "", 0, false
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

// ErrTooManyRows refuses a file of more than MaxRows rows. Its words are for a
// product list; another caller may have its own.
var ErrTooManyRows = unreadable("it has more than 10,000 products. Split it into smaller files")

// add appends a row, refusing a file past the limits.
func add(rows []Row, r Row, size *int) ([]Row, error) {
	if len(rows) >= MaxRows {
		return nil, ErrTooManyRows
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
		// ="0123" is how some systems make a spreadsheet keep the zeros.
		if v, ok := strings.CutPrefix(c, `="`); ok && strings.HasSuffix(v, `"`) {
			c = strings.TrimSuffix(v, `"`)
		}
		// So is '0123, as Shopify writes its SKUs and barcodes.
		if v, ok := strings.CutPrefix(c, "'"); ok && v != "" && strings.Trim(v, "0123456789") == "" {
			c = v
		}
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
