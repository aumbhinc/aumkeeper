package services

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/sheetimport"
)

// Items that the old register no longer sells (#1395). Each register has its
// own column for it. They are left out with the reason, and a value whose
// meaning isn't sure is said, not guessed.

var (
	// notSoldColumn says yes for an item that isn't sold, soldColumn no.
	notSoldColumn = regexp.MustCompile(`^(?:is )?(?:inactive|hidden|archived?|discontinued|disabled|deleted|obsolete|not for sale)$`)
	soldColumn    = regexp.MustCompile(`^(?:(?:is )?(?:active|enabled|sellable|for sale)|available for sale|show in register)$`)
	statusColumn  = regexp.MustCompile(`^(?:(?:item|product) )?status$`)

	markYes = map[string]bool{"y": true, "yes": true, "1": true, "true": true, "t": true, "x": true, "✓": true, "✔": true}
	markNo  = map[string]bool{"n": true, "no": true, "0": true, "false": true, "f": true}
	// statusSold are statuses of an item that is sold, though perhaps not
	// in stock today; statusNotSold of one that isn't.
	statusSold    = map[string]bool{"active": true, "enabled": true, "available": true, "for sale": true, "live": true, "in stock": true, "out of stock": true, "low stock": true}
	statusNotSold = map[string]bool{"inactive": true, "archived": true, "draft": true, "discontinued": true, "disabled": true, "hidden": true, "deleted": true, "obsolete": true, "not for sale": true}
)

const (
	saleSold = iota
	saleNotSold
	saleUnclear
)

// What a column about what is sold says.
const (
	marksNotSold = iota // yes: it isn't sold
	marksSold           // yes: it is
	marksStatus         // a word
)

type saleColumn struct{ index, kind int }

// saleMarks are a file's columns about what is still sold.
type saleMarks struct {
	names   []string
	columns []saleColumn

	skipped int
	unclear map[int][]string // the values, by column
	doubted map[int]int      // how many rows, by column
}

func newSaleMarks(names []string, body []sheetimport.Row) *saleMarks {
	m := &saleMarks{names: names, unclear: map[int][]string{}, doubted: map[int]int{}}
	for i, key := range keysOf(names) {
		kind := 0
		switch {
		case notSoldColumn.MatchString(key):
			kind = marksNotSold
		case soldColumn.MatchString(key):
			kind = marksSold
		case statusColumn.MatchString(key):
			kind = marksStatus
		default:
			continue
		}
		if !strings.Contains(strings.ToLower(names[i]), "metafields") && filledColumn(body, i) {
			m.columns = append(m.columns, saleColumn{i, kind})
		}
	}
	return m
}

// read is what a value means. An empty cell where others are marked as sold
// could mean either.
func (c saleColumn) read(value string) int {
	v := ""
	if len(value) <= 40 {
		v = strings.ToLower(value)
	} else {
		return saleUnclear
	}
	if blankCell[v] {
		v = ""
	}
	yes, no := markYes[v], markNo[v]
	switch c.kind {
	case marksStatus:
		yes, no = statusSold[v] || v == "", statusNotSold[v]
	case marksNotSold:
		yes, no = no || v == "", yes
	}
	switch {
	case yes:
		return saleSold
	case no:
		return saleNotSold
	}
	return saleUnclear
}

// reason says why the row's item isn't sold, or is "". It remembers what the
// notes have to say.
func (m *saleMarks) reason(r sheetimport.Row) string {
	doubts := map[int]string{}
	for _, c := range m.columns {
		v := ""
		if c.index < len(r.Cells) {
			v = r.Cells[c.index]
		}
		switch c.read(v) {
		case saleNotSold:
			return m.notSold(m.names[c.index], v)
		case saleUnclear:
			doubts[c.index] = v
		}
	}
	if filledCells(r) > 1 {
		for c, v := range doubts {
			m.doubt(c, v)
		}
	}
	return ""
}

func (m *saleMarks) notSold(column, value string) string {
	m.skipped++
	return "Your file marks this as not for sale (" + inNote(column) + ": " + value + "), so it is not added. If you do sell it, change that in the file."
}

func (m *saleMarks) doubt(col int, value string) {
	m.doubted[col]++
	if value == "" {
		value = "empty"
	}
	if value, _ = cutRunes(value, 20); len(m.unclear[col]) < 3 && !slices.Contains(m.unclear[col], value) {
		m.unclear[col] = append(m.unclear[col], value)
	}
}

// vendorReason is reason for row i of a Shopify or Square file, read from r.
// A Shopify product's status stands only on its first row. A draft or an
// archived product comes in as one, so it isn't sold but isn't lost either.
func (m *saleMarks) vendorReason(t *importTable, i int, r sheetimport.Row) string {
	if c, ok := t.cols["status"]; ok && t.body[i][c] != domain.ProductStatusActive {
		return ""
	}
	if t.source != SourceShopify {
		return m.reason(r)
	}
	for _, c := range m.columns {
		if c.kind == marksStatus && c.index < len(r.Cells) && c.read(r.Cells[c.index]) == saleUnclear {
			m.doubt(c.index, r.Cells[c.index])
		}
	}
	return ""
}

func (m *saleMarks) notes() (out []string) {
	if m.skipped > 0 {
		out = append(out, fmt.Sprintf("%d %s marked as not for sale in your file, so %s not added.", m.skipped, plural(m.skipped, "row is", "rows are"), plural(m.skipped, "it is", "they are")))
	}
	for _, col := range m.columns {
		c := col.index
		if n := m.doubted[c]; n > 0 {
			name := inNote(m.names[c])
			out = append(out, fmt.Sprintf("We can't tell whether you still sell %d %s: %s says %s. %s read like the others. Delete %s from the file if you don't sell %s.",
				n, plural(n, "product", "products"), name, strings.Join(m.unclear[c], ", "), plural(n, "It is", "They are"), plural(n, "it", "them"), plural(n, "it", "them")))
		}
	}
	return out
}
