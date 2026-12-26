package services

import (
	"bytes"
	"slices"
	"strings"

	"aumkeeper/internal/sheetimport"
)

// MaxStaffFileBytes is the largest Excel workbook read as a staff list. The
// people in it still have to fit the limits of a typed list.
const MaxStaffFileBytes = 2 << 20

// staffTitleRows is how many rows a title may take above the headings.
const staffTitleRows = 10

// isWorkbook reports whether src is a zip file, as every .xlsx is.
func isWorkbook(src []byte) bool { return bytes.HasPrefix(src, []byte("PK\x03\x04")) }

// staffWorkbookText turns an Excel workbook into the text of a staff list,
// so it is read, checked and cleaned by the same code. Cells in columns
// that aren't used stop here: only their headings go on, to be named on
// the check page. Each person keeps their row number.
func staffWorkbookText(src []byte) ([]byte, error) {
	if len(src) > MaxStaffFileBytes {
		return nil, staffListError("That file is too large. Keep only the staff list in it, or paste the names.")
	}
	sheets, err := sheetimport.Read(src)
	if err != nil || len(sheets) == 0 {
		return nil, staffListError("That Excel file could not be read. Save it as an Excel workbook (.xlsx) or CSV, or paste the names.")
	}
	// The first sheet with a heading row we know, or else the first sheet.
	rows, cols := sheets[0].Rows, []string(nil)
find:
	for _, sh := range sheets {
		for i, r := range sh.Rows[:min(len(sh.Rows), staffTitleRows)] {
			if c, _ := staffColumns(r.Cells); c != nil {
				rows, cols = lastHeadings(sh.Rows[i:], c)
				break find
			}
		}
	}
	var out staffListWriter
	for i, r := range rows {
		rec := make([]string, len(r.Cells))
		for j, v := range r.Cells {
			if i == 0 || cols == nil || j < len(cols) && cols[j] != "" {
				rec[j] = strings.TrimSpace(cellBreaks.Replace(v))
				if j < len(r.Numbers) && r.Numbers[j] {
					rec[j] = withoutZeros(rec[j])
				}
			}
		}
		if len(rec) > 0 && !allBlank(rec) {
			out.write(r.Line, rec)
		}
		if out.Len() > MaxStaffListBytes {
			break // StaffListText refuses it with the reason
		}
	}
	return []byte(out.String()), nil
}

// lastHeadings moves past headings that take more than one row, such as Name
// merged over two rows beside Phone and Email under Contact: the reader
// repeats a merged cell in each row, and the repeat is not a person. A
// column keeps an earlier heading when its last one is not one we know.
func lastHeadings(rows []sheetimport.Row, cols []string) ([]sheetimport.Row, []string) {
	for len(rows) > 1 {
		next, _ := staffColumns(rows[1].Cells)
		if next == nil {
			break
		}
		cells := slices.Clone(rows[1].Cells)
		for j, c := range cols {
			if j >= len(cells) {
				cells = append(cells, rows[0].Cells[j])
			} else if c != "" && next[j] == "" {
				cells[j] = rows[0].Cells[j]
			}
		}
		rows = slices.Clone(rows[1:])
		rows[0].Cells = cells
		cols, _ = staffColumns(cells)
	}
	return rows, cols
}

// withoutZeros is a number cell without the zeros its format puts in front,
// when eight or nine digits are left. 123456789 shown as 0123456789 looks
// like a phone number, and dropSSN has to see it as it is stored.
func withoutZeros(v string) string {
	if d := strings.TrimLeft(digits(v), "0"); strings.HasPrefix(v, "0") && (len(d) == 8 || len(d) == 9) && strings.Trim(v, "0123456789- ") == "" {
		return d
	}
	return v
}

// NamesOnly reports whether the plan adds everyone on the list and nothing
// on it needs a look: each line is a new name with no other detail.
func (p StaffListPlan) NamesOnly() bool {
	if p.Add == 0 || p.Skip > 0 || p.Fix > 0 || p.Headings || p.Removed {
		return false
	}
	for _, l := range p.Lines {
		if len(l.Notes) > 0 || l.HasDetails {
			return false
		}
	}
	return true
}
