// Package invoicefile reads the lines of a supplier's invoice from the rows
// of a CSV or Excel file (#1760): which columns say what, how many units
// arrived and what they cost. It finds no products and records nothing. What
// it can't tell it says, and never guesses.
package invoicefile

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	currencies "aumkeeper/internal/currency"
	"aumkeeper/internal/money"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/sheetimport"
)

// MaxLines is the most lines one purchase takes. A longer file is refused
// whole.
const MaxLines = 200

// maxCents is the largest amount read, as on the purchase form.
const maxCents = 99_999_999_999

// Refusal is why a file is not used at all, as a sentence for the owner.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// Line is one line of the invoice: what the file says and, when Problem is
// "", what it means.
type Line struct {
	Row   int // in the file, from 1
	Codes []string
	Name  string
	// As written in the file, "" when it says nothing.
	Quantity, CaseSize, Cost, Total string

	Units   int   // how many arrived: cases when Size is above 1
	Size    int   // units in a case, 1 for single units
	Cents   int64 // what one of them cost, a case or a unit
	Problem string
	// Aside is a row that is no delivery: none arrived, or it stands below
	// the invoice's total.
	Aside bool
	// Undecided says that Problem is only that the file doesn't say what the
	// quantity counts, or the cost is for: the owner's word may settle it.
	Undecided bool
	// QuantityByOwner and CostByOwner say which of the two the owner's word
	// settled on this line: what the quantity counts, what the cost is for.
	QuantityByOwner, CostByOwner bool

	facts facts
}

// Counts is what the owner says the file's quantity counts.
type Counts int

const (
	AsFileSays Counts = iota // nothing beyond the file
	Cases
	Units
)

// facts are a line's figures and what the file says about them.
type facts struct {
	qty, size       int   // size is 0 when the file gives none
	cents, sum      int64 // sum is -1 when the file gives no total
	counted, priced measure
	cur             currencies.Currency
}

// As is the line read with the owner's word for what the quantity counts.
func (l Line) As(c Counts) Line {
	if l.facts.qty == 0 {
		return l // its figures can't be read
	}
	f := l.facts
	l.Units, l.Size, l.Cents, l.Problem, l.Undecided = f.with(c)
	if _, _, _, _, open := f.meaning(); open && l.Problem == "" {
		l.QuantityByOwner = f.counted == unsaid
		// A total says that the cost is for what the quantity counts.
		l.CostByOwner = f.priced == unsaid && (f.sum < 0 || f.cents == 0)
	}
	if l.Problem == "" && l.Cents > maxCents/int64(l.Units) {
		l.Problem = "its cost is too large"
	}
	return l
}

// Column says which column was used for what.
type Column struct{ Use, Heading string }

// File is an invoice as read.
type File struct {
	Columns []Column
	NotUsed []string // headings nothing was read from
	// Discounts are the headings of discounts and deposits. None is ever taken
	// off a cost: a line with one is left out, unless its net total shows that
	// its cost is already what was paid.
	Discounts []string
	Lines     []Line
	// Sheet and OtherSheets name a workbook's sheet with the lines and those
	// that were not read.
	Sheet       string
	OtherSheets []string
	// Supplier and Invoice are what a labelled cell above the lines says, ""
	// when there is none or more than one answer.
	Supplier, Invoice string
}

// Read finds the invoice's lines in the sheets of a file. Amounts are in the
// business's currency, and counts is what the owner says the quantity counts
// where the file doesn't. The error is always a Refusal.
func Read(sheets []sheetimport.Sheet, cur currencies.Currency, counts Counts) (File, error) {
	t, at := choose(sheets)
	if at < 0 {
		return File{}, Refusal("We couldn't find the row with the column names. It needs a name such as Barcode or Description, one for how many arrived, such as Quantity, and one for the cost.")
	}
	out := File{Sheet: sheets[at].Name}
	for i, s := range sheets {
		if i != at {
			out.OtherSheets = append(out.OtherSheets, s.Name)
		}
	}
	qty, err := t.only(quantity, "how many arrived")
	if err != nil {
		return File{}, err
	}
	price, err := t.only(cost, "the cost")
	if err != nil {
		return File{}, err
	}
	codes, names := t.columns(code), t.columns(name)
	// "Item" or "Product" beside a surer name for the description is its number.
	for c, h := range t.heads {
		if h.field == name && !slices.Contains(names, c) && slices.Contains([]string{"item", "product"}, sheetimport.NormalizeHeader(t.title(c))) {
			codes = append(codes, c)
		}
	}
	uoms, sizes, totals := t.columns(measured), t.columns(caseSize), t.columns(total)
	// A net column is the line total where the file has no other, and otherwise
	// has to agree with it.
	nets, checks := t.columns(net), t.columns(net)
	if len(totals) == 0 {
		totals, checks = nets, nil
	}
	offs := t.columns(adjusted)
	// Beside a back-order column, only a quantity headed as shipped or received
	// is surely what arrived.
	var backs []int
	if t.heads[qty].rank > 0 {
		backs = t.columns(backOrdered)
	}

	used := map[int]bool{}
	for _, u := range []struct {
		use  string
		cols []int
	}{{"Product code", codes}, {"Description", names}, {"How many", []int{qty}}, {"Counted in", uoms}, {"Units in a case", sizes}, {"Cost", []int{price}}, {"Line total", totals}, {"Net total", checks}, {"Back ordered", backs}} {
		for _, c := range u.cols {
			used[c] = true
			out.Columns = append(out.Columns, Column{u.use, t.title(c)})
		}
	}
	for _, c := range offs {
		used[c] = true
		out.Discounts = append(out.Discounts, t.title(c))
	}
	for c := range t.heads {
		if !used[c] && t.title(c) != "" {
			out.NotUsed = append(out.NotUsed, t.title(c))
		}
	}

	width, ended := len(t.heads), 0 // the row of the first total
	for _, r := range t.rows[t.header+1:] {
		// A stray quotation mark joins whole lines into one.
		if width > 1 && r.Joined >= width-1 {
			return File{}, Refusal(fmt.Sprintf("Line %d has a quotation mark that joins it to the next line. Remove it, or save the invoice as an Excel file (.xlsx), and choose the file again.", r.Line))
		}
		l := Line{Row: r.Line, Quantity: cell(r, qty), Cost: cell(r, price)}
		for _, c := range codes {
			if v := cell(r, c); v != "" {
				l.Codes = append(l.Codes, v)
			}
		}
		for _, c := range names {
			if v := cell(r, c); v != "" && l.Name == "" {
				l.Name = v
			}
		}
		named := len(l.Codes) > 0 || l.Name != ""
		if t.repeated(r) {
			continue // the headings of the next page
		}
		if isTotal(l) || !named && slices.ContainsFunc(r.Cells, totalWords.MatchString) {
			ended = cmp.Or(ended, r.Line)
			continue
		}
		if !named && (l.Quantity == "" || l.Cost == "") {
			continue // a remark, or figures of nothing
		}
		var sizeTwice, totalTwice bool
		l.CaseSize, sizeTwice = agreed(r, sizes)
		l.Total, totalTwice = agreed(r, totals)
		paid, paidTwice := agreed(r, nets)
		if l.Total == "" {
			l.Total = paid
		}
		if commaDecimals(l.Cost) || commaDecimals(l.Total) || commaDecimals(paid) {
			return File{}, Refusal(fmt.Sprintf("Line %d has an amount with a comma before the cents. Write amounts with a dot, such as 1234.50, and choose the file again.", r.Line))
		}
		counted, strange := t.heads[qty].per, ""
		for _, c := range uoms {
			m, known := uomOf(cell(r, c))
			if counted = counted.and(m); !known {
				strange = cell(r, c)
			}
		}
		later, laterIn := t.something(r, backs, cur)
		off, offIn := t.something(r, offs, cur)
		switch {
		case ended > 0:
			l.Aside = true
			l.Problem = fmt.Sprintf("it comes after the total on line %d of the file", ended)
		case r.Hidden:
			l.Problem = "this row is hidden in the file"
		// In a CSV file a value too many or too few puts the rest under the
		// wrong headings.
		case r.Width > 0 && (r.Width < width || len(r.Cells) > width):
			l.Problem = "it doesn't have as many values as there are columns, so they may be under the wrong headings"
		case slices.Contains([]string{l.Quantity, l.CaseSize, l.Cost, l.Total, paid}, sheetimport.NoFormulaValue):
			l.Problem = "it has a formula without a saved result. Open the file in Excel and save it again"
		case !named:
			l.Problem = "it has no product code or description"
		case sizeTwice:
			l.Problem = "two columns disagree on how many are in a case"
		case totalTwice || paidTwice:
			l.Problem = totalsDisagree
		case strange != "":
			l.Problem = fmt.Sprintf("the file counts it in “%s”, a unit we don't know", clip(strange, 15))
		case later != "":
			l.Problem = fmt.Sprintf("the file shows “%s” under “%s”, and doesn't say whether “%s” is what was ordered or what arrived", clip(later, 15), clip(laterIn, 30), clip(t.title(qty), 30))
		default:
			if off != "" {
				off = fmt.Sprintf("“%s” under “%s”", clip(off, 15), clip(offIn, 30))
			}
			l.settle(counted, t.heads[price].per, paid, off, cur)
			l = l.As(counts)
		}
		out.Lines = append(out.Lines, l)
	}
	if n := len(out.Lines); n > MaxLines {
		return File{}, Refusal(fmt.Sprintf("This file has %d lines, and one purchase can have at most %d. Nothing was taken from it. Split it, and record each part with its share of the bill, adding -2 to the invoice number of the second.", n, MaxLines))
	}
	if len(out.Lines) == 0 {
		return File{}, Refusal("There are no lines below the column names.")
	}
	out.Supplier = labelled(t, "supplier", "supplier name", "vendor", "vendor name")
	if out.Invoice = labelled(t, "invoice number", "invoice no", "invoice num", "inv number", "inv no"); !number.MatchString(out.Invoice) {
		out.Invoice = ""
	}
	return out, nil
}

// choose takes the first sheet whose headings name an item, a quantity and a
// cost. Without one it is the first with any headings, to say what is missing.
func choose(sheets []sheetimport.Sheet) (t table, at int) {
	at = -1
	for i, s := range sheets {
		x, found := find(s.Rows)
		if found == 0 {
			continue
		}
		if x.has(quantity) && x.has(cost) {
			return x, i
		}
		if at < 0 {
			t, at = x, i
		}
	}
	return t, at
}

// only is the one column for f. None, or two that are as likely, refuse the
// file.
func (t table) only(f field, what string) (int, error) {
	cols := t.columns(f)
	switch {
	case len(cols) == 1:
		return cols[0], nil
	case len(cols) == 0 && f == quantity && t.has(ordered):
		return 0, Refusal("The file says how many were ordered, but not how many arrived. Add a column named Shipped, and choose the file again.")
	case len(cols) == 0:
		return 0, Refusal(fmt.Sprintf("We couldn't tell which column says %s. Name it %s in the file, and choose the file again.", what, map[field]string{quantity: "Quantity, Cases or Units", cost: "Unit cost or Case cost"}[f]))
	}
	var titles []string
	for _, c := range cols {
		titles = append(titles, "“"+clip(t.title(c), 40)+"”")
	}
	return 0, Refusal(fmt.Sprintf("More than one column could say %s: %s. Keep the right one, remove the others from the file, and choose it again.", what, strings.Join(titles[:min(len(titles), 5)], " and ")))
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// repeated reports the headings printed again, as at the top of a page.
func (t table) repeated(r sheetimport.Row) bool {
	same := 0
	for c, h := range t.heads {
		if h.field == unused {
			continue
		}
		if !strings.EqualFold(cell(r, c), cell(t.rows[t.header], c)) {
			return false
		}
		same++
	}
	return same > 0
}

var totalWords = regexp.MustCompile(`(?i)^(?:(?:(?:grand|sub|invoice|order|page|net|merchandise|products?)[ -]?)*totals?(?: (?:due|amount|items?|units|cases|pieces|qty|quantity|products?))?|(?:amount|balance) due) ?:?$`)

// isTotal reports a row whose only name is a word for a total.
func isTotal(l Line) bool {
	names := slices.Clone(l.Codes)
	if l.Name != "" {
		names = append(names, l.Name)
	}
	return len(names) > 0 && !slices.ContainsFunc(names, func(s string) bool { return !totalWords.MatchString(s) })
}

// something is what one of the columns says of a row, and its heading, or ""
// when they are empty or say nothing: a zero, or the dash that stands for one.
func (t table) something(r sheetimport.Row, cols []int, cur currencies.Currency) (value, title string) {
	for _, c := range cols {
		v := cell(r, c)
		if n := bare(strings.TrimSuffix(v, "%"), cur); n == "" || n == "-" || n == "–" || digits(n) != "" && strings.Trim(n, "0.") == "" {
			continue
		}
		return v, t.title(c)
	}
	return "", ""
}

// agreed is what the columns say of a row, and whether they say two things.
func agreed(r sheetimport.Row, cols []int) (value string, differ bool) {
	for _, c := range cols {
		switch v := cell(r, c); {
		case v == "" || v == value:
		case value == "":
			value = v
		default:
			differ = true
		}
	}
	return value, differ
}

// labelled is the value beside one of the labels above the lines, "Invoice
// #: 1001" or "Vendor" with the name in the next filled cell. Two different
// values are none.
func labelled(t table, labels ...string) string {
	found := ""
	for _, r := range t.rows[:t.header] {
		for c, text := range r.Cells {
			label, value, _ := strings.Cut(text, ":")
			if !slices.Contains(labels, sheetimport.NormalizeHeader(label)) {
				continue
			}
			for next := c + 1; strings.TrimSpace(value) == "" && next < len(r.Cells); next++ {
				value = r.Cells[next]
			}
			value = strings.Join(strings.Fields(value), " ")
			if value == "" || headingOf(value).field != unused || strings.HasSuffix(value, ":") {
				continue
			}
			if found != "" && found != value {
				return ""
			}
			found = value
		}
	}
	return found
}

const totalsDisagree = "two columns disagree on the line's total"

// settle reads the line's figures, or says why they can't be read or used.
// paid is the line's net total and off its discount or deposit, "" when the
// file has none. A discounted line is used only when the net total is quantity
// × cost: then the cost is what was paid. Any other total may be from before
// the discount, and nothing is ever taken off or shared out here.
func (l *Line) settle(counted, priced measure, paid, off string, cur currencies.Currency) {
	qty, problem := wholeNumber(l.Quantity, repository.MaxReceiptUnits)
	switch {
	case l.Quantity == "":
		l.Problem = "it doesn't say how many arrived"
		return
	case problem != "":
		l.Problem = "how many arrived " + problem
		return
	case qty == 0:
		l.Problem, l.Aside = "none arrived", true
		return
	}
	size := 0
	if l.CaseSize != "" {
		if size, problem = wholeNumber(l.CaseSize, repository.MaxPackUnits); problem != "" || size == 0 {
			l.Problem = "how many are in a case " + cmp.Or(problem, "is 0")
			return
		}
	}
	if l.Cost == "" {
		l.Problem = "it has no cost"
		return
	}
	cents, problem := amount(l.Cost, cur)
	if problem != "" {
		l.Problem = "its cost " + problem
		return
	}
	sum := int64(-1)
	if l.Total != "" {
		if sum, problem = amount(l.Total, cur); problem != "" {
			l.Problem = "its total " + problem
			return
		}
	}
	last := int64(-1)
	if paid != "" {
		if last, problem = amount(paid, cur); problem != "" {
			l.Problem = "its net total " + problem
			return
		}
	}
	switch {
	case off != "" && last != int64(qty)*cents:
		l.Problem = "the file shows a discount or deposit on it (" + off + "), and its cost may be from before that. Enter it by hand at what was paid"
		return
	case last >= 0 && last != sum:
		l.Problem = totalsDisagree
		return
	}
	l.facts = facts{qty: qty, size: size, cents: cents, sum: sum, counted: counted, priced: priced, cur: cur}
}

// eitherCost is why a unit's cost for a quantity of cases is left out when no
// total says which it is.
const eitherCost = "without a line total, its unit cost may be for a case or for a single unit. Name that column Case cost, or add the line totals"

// with is the case rule (meaning) and, only where that leaves a line
// undecided, the owner's word. A line the file decides stays as the file has
// it, whatever the owner said.
//
// The owner says what the quantity counts. The cost is then for one of those,
// as the line's total confirms when there is one: a case line at that cost a
// case, or single units at that cost, whose case size is not used. No figure
// changes. A line is left out when:
//   - the file says the opposite about its quantity;
//   - the owner says cases and the file has no case size;
//   - the owner says cases, there is no total and the cost is headed as a
//     unit's: it may be that or, as many suppliers write, a case's;
//   - the owner says single units and the cost is headed as a case's.
func (f facts) with(c Counts) (units, per int, each int64, problem string, undecided bool) {
	units, per, each, problem, undecided = f.meaning()
	no := func(why string) (int, int, int64, string, bool) { return 0, 0, 0, why, false }
	switch {
	case c == Cases && problem == "" && f.size == 0 && f.counted == unsaid:
		return no("you said the quantity counts cases, but the file doesn't say how many units are in this one")
	case !undecided || c == AsFileSays:
		return units, per, each, problem, undecided
	case c == Cases && f.counted == single:
		return no("you said the quantity counts cases, but the file says single units")
	case c == Units && f.counted == byCase:
		return no("you said the quantity counts single units, but the file says cases")
	case c == Units && f.priced == byCase:
		return no("you said the quantity counts single units, but its cost is for a case")
	case c == Units:
		return f.qty, 1, f.cents, "", false
	case f.priced == single && f.sum < 0 && f.cents != 0:
		return no(eitherCost)
	}
	return f.qty, f.size, f.cents, "", false
}

// meaning is the case rule. It says what a line's quantity counts and what
// its cost is the cost of, from what the file says of each (counted, by the
// quantity's heading and the unit of measure, and priced, by the cost's
// heading) and from the arithmetic. Whenever more than one reading fits, the
// line is undecided. size is 0 when the file gives no case size, and sum -1
// when it gives no line total.
//
// No case size, or a case of 1: single units. A total has to be quantity ×
// cost to the cent. A line counted or priced by the case without a size is
// left out: how many units arrived is not known.
//
// A case size and a total:
//   - quantity × cost = total: the cost is for what the quantity counts. It
//     is a case line when the file says the quantity is cases or the cost a
//     case's, single units when it says the quantity is units, and undecided
//     otherwise. "Unit price" alone doesn't settle it: many suppliers call a
//     case the unit.
//   - quantity × case size × cost = total: the quantity is cases and the cost
//     one unit's, so a case costs case size × cost, exactly. Only a total
//     that confirms it ever multiplies a cost.
//   - neither, or a heading that says the opposite: left out.
//
// A case size and no total:
//   - what the quantity counts has to be said. The cost's heading doesn't say
//     it, so without a word about the quantity the line is undecided.
//   - cases at a case's cost are a case line, and units at a unit's cost
//     single units.
//   - cases at a unit's cost are left out (eitherCost), and units at a case's
//     cost too, for the headings disagree.
//   - a cost that says neither is undecided.
//
// A cost of nothing fits every reading of the arithmetic, so it is read like a
// line without a total, but it is nothing for a case and for a unit alike.
func (f facts) meaning() (units, per int, each int64, problem string, undecided bool) {
	qty, size, cents, sum, counted, priced, cur := f.qty, f.size, f.cents, f.sum, f.counted, f.priced, f.cur
	no := func(why string) (int, int, int64, string, bool) { return 0, 0, 0, why, false }
	if counted == unclear || priced == unclear {
		return no("the file isn't clear about whether it is counted in cases or single units")
	}
	disagree := fmt.Sprintf("%s × %s is %s, but its total is %s", strconv.Itoa(qty), cur.Cents(cents), cur.Cents(int64(qty)*cents), cur.Cents(max(sum, 0)))
	if size <= 1 {
		switch {
		case size == 0 && (counted == byCase || priced == byCase):
			return no("it is by the case, but the file doesn't say how many units are in one")
		case sum >= 0 && int64(qty)*cents != sum:
			return no(disagree)
		}
		return qty, 1, cents, "", false
	}
	if int64(qty)*int64(size) > repository.MaxReceiptUnits {
		return no("that is too many units")
	}
	const opposite = "its figures don't fit what the headings say about cases and units"
	unknown := fmt.Sprintf("the file doesn't say whether %d means cases or single units", qty)
	free := cents == 0 && sum <= 0
	if sum >= 0 && !free {
		switch sum {
		case int64(qty) * cents:
			switch {
			case counted == single && priced == byCase:
				return no(opposite)
			case counted == byCase || priced == byCase:
				return qty, size, cents, "", false
			case counted == single:
				return qty, 1, cents, "", false
			}
			return 0, 0, 0, unknown, true
		case int64(qty) * int64(size) * cents:
			if counted == single || priced == byCase {
				return no(opposite)
			}
			return qty, size, int64(size) * cents, "", false
		}
		return no(disagree)
	}
	switch {
	case counted == unsaid:
		return 0, 0, 0, unknown, true
	case counted == single && priced == byCase:
		return no(opposite)
	case counted == byCase && (priced == byCase || free):
		return qty, size, cents, "", false
	case counted == byCase && priced == single:
		return no(eitherCost)
	case counted == single && (priced == single || free):
		return qty, 1, cents, "", false
	}
	return 0, 0, 0, "the file doesn't say whether the cost is for a case or a single unit", true
}

var (
	plain    = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?$`)
	grouped  = regexp.MustCompile(`^[0-9]{1,3}(?:,[0-9]{2,3})*,[0-9]{3}(?:\.[0-9]+)?$`)
	centsTen = regexp.MustCompile(`^[^0-9.,]*[0-9]{1,3}(?:\.?[0-9]{3})*,[0-9]{1,2}[^0-9.,]*$`)
)

// commaDecimals reports "2,99" or "1.234,50".
func commaDecimals(s string) bool { return centsTen.MatchString(s) }

// digits is a number as written without its separators, or "".
func digits(s string) string {
	switch {
	case grouped.MatchString(s):
		return strings.ReplaceAll(s, ",", "")
	case plain.MatchString(s):
		return s
	}
	return ""
}

// wholeNumber reads "2", "2.00" or "1,200". problem ends a sentence.
func wholeNumber(s string, most int) (n int, problem string) {
	if belowZero(s, currencies.Currency{}) {
		return 0, "is below zero, as on a return or credit"
	}
	whole, part, _ := strings.Cut(digits(s), ".")
	if whole == "" {
		return 0, "can't be read"
	}
	if strings.Trim(part, "0") != "" {
		return 0, "isn't a whole number"
	}
	n, err := strconv.Atoi(whole)
	if err != nil || n > most {
		return 0, "is too large"
	}
	return n, ""
}

// belowZero reports a figure that is clearly negative: "-3.00", "3.00-" or
// "(3.00)", with the currency inside or outside. A date, "200/-" and "3.00
// (case)" are not figures at all.
func belowZero(s string, cur currencies.Currency) bool {
	v := strings.ReplaceAll(bare(s, cur), "−", "-")
	in, ok := strings.CutPrefix(v, "-")
	if !ok {
		in, ok = strings.CutSuffix(v, "-")
	}
	if !ok && strings.HasPrefix(v, "(") && strings.HasSuffix(v, ")") {
		in, ok = v[1:len(v)-1], true
	}
	return ok && strings.Trim(digits(bare(in, cur)), "0.") != ""
}

// bare is an amount without the business's currency.
func bare(s string, cur currencies.Currency) string {
	v := strings.TrimSpace(s)
	for _, mark := range []string{cur.Code, strings.TrimSpace(cur.Symbol)} {
		if n := len(mark); n > 0 && len(v) > n && strings.EqualFold(v[:n], mark) {
			v = v[n:]
			if mark[n-1] != '$' {
				v = strings.TrimPrefix(v, ".") // "Rs.500"
			}
		} else if n > 0 && len(v) > n && strings.EqualFold(v[len(v)-n:], mark) {
			v = v[:len(v)-n]
		}
		v = strings.TrimSpace(v)
	}
	if strings.HasPrefix(v, ".") {
		v = "0" + v // ".50"
	}
	return v
}

// amount reads money in the business's currency, to the cent. Zeros after
// the cents say nothing more; other digits there do, and are not rounded.
// problem ends a sentence.
func amount(s string, cur currencies.Currency) (cents int64, problem string) {
	if belowZero(s, cur) {
		return 0, "is below zero, as on a return or credit"
	}
	v := digits(bare(s, cur))
	if whole, part, ok := strings.Cut(v, "."); ok && len(part) > 2 {
		if strings.Trim(part[2:], "0") != "" {
			return 0, "isn't in whole cents"
		}
		v = whole + "." + part[:2]
	}
	c, err := money.Parse(v)
	if err != nil {
		return 0, "can't be read as an amount in " + cur.Code
	}
	if c > maxCents {
		return 0, "is too large"
	}
	return int64(c), ""
}
