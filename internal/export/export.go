// Package export writes a business's records as CSV files in one ZIP
// (#62). It has no database code, so the file format is easy to test.
package export

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"fmt"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/currency"
)

// Table is one CSV file: a name without ".csv", column names and rows.
type Table struct {
	Name   string
	Header []string
	Rows   [][]string
}

// Zip writes one CSV per table plus a short README.
func Zip(tables []Table, business string, now time.Time, in currency.Locale) ([]byte, error) {
	tables = withCurrency(tables, in)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	var readme strings.Builder
	fmt.Fprintf(&readme, "AumKeeper export for %s\nMade %s\n\nOne CSV file per kind of record. Columns ending in _id link records across files (for example orders.customer_id is customers.id). Money is in dollars; times are UTC. Staff Social Security numbers are not included.\n\n",
		strings.Join(strings.Fields(business), " "), now.Format("January 2, 2006 3:04 PM MST"))
	for _, t := range tables {
		fmt.Fprintf(&readme, "%s.csv: %d rows\n", t.Name, len(t.Rows))
		f, err := zw.CreateHeader(&zip.FileHeader{Name: t.Name + ".csv", Method: zip.Deflate, Modified: now})
		if err != nil {
			return nil, err
		}
		cw := csv.NewWriter(f)
		if err := cw.Write(t.Header); err != nil {
			return nil, err
		}
		for _, row := range t.Rows {
			cells := make([]string, len(row))
			for i, c := range row {
				cells[i] = Cell(c)
			}
			if err := cw.Write(cells); err != nil {
				return nil, err
			}
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			return nil, err
		}
	}
	f, err := zw.CreateHeader(&zip.FileHeader{Name: "README.txt", Method: zip.Deflate, Modified: now})
	if err != nil {
		return nil, err
	}
	text := readme.String()
	if code := currency.For(in.Currency).Code; code != currency.DefaultCode {
		text = strings.Replace(text, "Money is in dollars", "Money is in "+code+" (AumKeeper plan charges are in USD)", 1)
	}
	if _, err := f.Write([]byte(text)); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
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
