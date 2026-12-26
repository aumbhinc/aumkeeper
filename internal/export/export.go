// Package export writes a business's records as CSV files in one ZIP
// (#62). It has no database code, so the file format is easy to test.
package export

import (
	"archive/zip"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/currency"
)

// Sink receives a business's records one row at a time, so an export never
// has to hold a whole file. File starts the next file; Row adds a row to it.
// Row may not keep cells: the caller reuses it.
type Sink interface {
	File(name string, header []string) error
	Row(cells []string) error
}

// Access is what the person exporting may see beyond the ordinary records.
// The zero value leaves all of it out.
type Access struct {
	Payroll bool // payroll runs, pay rates and dependents
	Owner   bool // records whose pages only the owner may open
}

// Writer is a Sink that writes one CSV per file into a ZIP as the rows
// arrive, then a short README. Until Close succeeds the output has no ZIP
// directory, so an export that stopped partway can't be opened as if it
// were complete: after an error, never call Close.
type Writer struct {
	zw     *zip.Writer
	now    time.Time
	readme strings.Builder

	code     string      // the business's currency
	csv      *csv.Writer // the open file, or nil
	name     string
	currency string // what the open file's currency column says, or ""
	rows     int
	cells    []string
}

// NewWriter starts a ZIP of business's records on w. Its amounts are in
// in's currency: files that hold them end with a currency column (#1336).
func NewWriter(w io.Writer, business string, now time.Time, in currency.Locale) *Writer {
	e := &Writer{zw: zip.NewWriter(w), now: now, code: currency.For(in.Currency).Code}
	money := "Money is in dollars, or in cents where a column name ends in cents"
	if e.code != currency.DefaultCode {
		money = "Money is in " + e.code + ", or in hundredths of " + e.code + " where a column name ends in cents (AumKeeper plan charges, in subscription.csv, plan_orders.csv and plan_payments.csv, are in USD)"
	}
	fmt.Fprintf(&e.readme, "AumKeeper export for %s\nMade %s\n\nOne CSV file per kind of record. Columns ending in _id link records across files (for example orders.customer_id is customers.id). %s; times are UTC. Staff Social Security numbers are not included. In purchase_order_items.csv a line with pack_units above 1 counts cases of that many units, and its unit_cost_cents is the cost of one case.\n\n",
		strings.Join(strings.Fields(business), " "), now.Format("January 2, 2006 3:04 PM MST"), money)
	return e
}

// File finishes the current file and starts name.csv.
func (e *Writer) File(name string, header []string) error {
	if err := e.endFile(); err != nil {
		return err
	}
	f, err := e.create(name + ".csv")
	if err != nil {
		return err
	}
	e.csv, e.name, e.rows = csv.NewWriter(f), name, 0
	e.currency = e.currencyOf(name)
	if e.currency != "" {
		header = append(header[:len(header):len(header)], "currency")
	}
	return e.csv.Write(header)
}

// Row adds one row to the current file.
func (e *Writer) Row(cells []string) error {
	if e.csv == nil {
		return errors.New("export: row before the first file")
	}
	e.cells = e.cells[:0]
	for _, c := range cells {
		e.cells = append(e.cells, Cell(c))
	}
	if e.currency != "" {
		e.cells = append(e.cells, e.currency)
	}
	e.rows++
	return e.csv.Write(e.cells)
}

// Close adds the README and the ZIP directory. It does not close the
// underlying writer.
func (e *Writer) Close() error {
	if err := e.endFile(); err != nil {
		return err
	}
	f, err := e.create("README.txt")
	if err != nil {
		return err
	}
	if _, err := io.WriteString(f, e.readme.String()); err != nil {
		return err
	}
	return e.zw.Close()
}

func (e *Writer) endFile() error {
	if e.csv == nil {
		return nil
	}
	e.csv.Flush()
	if err := e.csv.Error(); err != nil {
		return err
	}
	fmt.Fprintf(&e.readme, "%s.csv: %d rows\n", e.name, e.rows)
	e.csv = nil
	return nil
}

func (e *Writer) create(name string) (io.Writer, error) {
	return e.zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: e.now})
}

// Cell keeps numbers as they are (a refund of -12.00 stays a
// number) and stops other text from being read as a spreadsheet formula.
func Cell(s string) string {
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return s
	}
	return safe(s)
}

// Slug is a file-name-safe version of the business name.
func Slug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 40 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// safe stops spreadsheet apps from treating a cell as a formula.
func safe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// ListWriter is a Sink that writes one record kind as a plain CSV, for an
// owner who wants one list and not the whole ZIP. It takes one file only.
type ListWriter struct {
	w     io.Writer
	csv   *csv.Writer
	cells []string
}

func NewListWriter(w io.Writer) *ListWriter { return &ListWriter{w: w} }

// File writes the column names. The byte order mark is what makes Excel read
// the accents in "Café" right.
func (l *ListWriter) File(name string, header []string) error {
	if l.csv != nil {
		return fmt.Errorf("export: %s is a second file in a single list", name)
	}
	if _, err := io.WriteString(l.w, "\uFEFF"); err != nil {
		return err
	}
	l.csv = csv.NewWriter(l.w)
	return l.csv.Write(header)
}

// Row adds one row, with the same formula protection as the ZIP.
func (l *ListWriter) Row(cells []string) error {
	if l.csv == nil {
		return errors.New("export: row before the first file")
	}
	l.cells = l.cells[:0]
	for _, c := range cells {
		l.cells = append(l.cells, Cell(c))
	}
	return l.csv.Write(l.cells)
}

// Close sends what is still held back. It does not close the writer below.
func (l *ListWriter) Close() error {
	if l.csv == nil {
		return errors.New("export: the list was never started")
	}
	l.csv.Flush()
	return l.csv.Error()
}
