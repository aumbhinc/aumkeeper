package posreport

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"aumkeeper/internal/sheetimport"
)

// Problem is why a report can't be read as it is.
type Problem string

const (
	NoHeadings Problem = "headings" // no row names the columns
	NoSales    Problem = "sales"    // no column holds what was sold
	NoProduct  Problem = "product"  // no product, department or day
	NoRows     Problem = "rows"     // the columns are there, no row is a sale
)

// NeedColumns is the error for a file that can be read once the owner says
// which column is which. Send the answer in Options.Columns, by index into
// Headers.
type NeedColumns struct {
	Problem Problem
	Message string // for the owner
	Sheet   string
	Row     int      // where the headings were found, 0 when they weren't
	Headers []string // every column in order; "Column 3" for one without a heading
	Guess   []Column // the columns that were recognized
}

func (e *NeedColumns) Error() string { return e.Message }

// ErrNoSheet means that the workbook has no worksheet of the name asked for.
var ErrNoSheet = errors.New("the file has no sheet of that name with rows in it")

// Read reads one sales report from any register, as CSV or .xlsx. The error
// is a *NeedColumns when the owner can settle it, sheetimport.ErrUnreadable
// when the file is not a spreadsheet, or ErrNoSheet.
//
// Every row under the headings is either in Lines or in Skipped. Line.Date
// is the start of the day at Options.Location (UTC when nil). In
// Options.Columns, -1 says that the file has no such column. Cells are only
// ever text: a formula in one is not run.
func Read(data []byte, opt Options) (Report, error) {
	if opt.Exponent < 0 || opt.Exponent > 3 {
		return Report{}, fmt.Errorf("posreport: a currency with %d decimals is not supported", opt.Exponent)
	}
	sheets, err := sheetimport.Read(data)
	if err != nil {
		// sheetimport speaks of products; these rows are sales.
		if strings.Contains(err.Error(), "10,000 products") {
			return Report{}, fmt.Errorf("%w: this report has more than 10,000 rows. Export fewer days at a time, or sales by product instead of by receipt", sheetimport.ErrUnreadable)
		}
		return Report{}, err
	}
	var need *NeedColumns
	for i, s := range sheets {
		if s.Rows == nil || opt.Sheet != "" && s.Name != opt.Sheet {
			continue
		}
		rep, problem := readSheet(s, opt)
		if problem == nil {
			if len(sheets) > 1 && opt.Sheet == "" {
				rep.Notes = append(rep.Notes, fmt.Sprintf("The file has %d sheets. Only %q was read.", len(sheets), short(sheets[i].Name)))
			}
			return rep, nil
		}
		if need == nil || len(problem.Guess) > len(need.Guess) {
			need = problem
		}
	}
	if need == nil {
		return Report{}, ErrNoSheet
	}
	return Report{}, need
}

func readSheet(s sheetimport.Sheet, opt Options) (Report, *NeedColumns) {
	t := &table{opt: opt, sheet: s.Name, all: s.Rows}
	t.findHeadings()
	t.decimals()
	t.pick()
	problem := func(p Problem, message string) *NeedColumns {
		e := &NeedColumns{Problem: p, Message: message, Sheet: s.Name}
		if t.head >= 0 {
			e.Row = t.all[t.head].Line
		}
		for i := range t.headers {
			e.Headers = append(e.Headers, t.header(i))
		}
		e.Guess, _ = t.columns()
		return e
	}
	if !t.found && len(opt.Columns) == 0 {
		return Report{}, problem(NoHeadings, "No row with column names such as Item, Quantity and Net Sales was found. Choose what each column holds, or export the report again with its headings.")
	}
	t.settleSales()
	if t.by == byNothing {
		return Report{}, problem(NoSales, "No column with the sales amount was found. Choose the column that shows what each row sold for.")
	}
	product := t.has(FieldName) || t.has(FieldCode)
	if !product && !t.has(FieldCategory) && !t.has(FieldDate) {
		return Report{}, problem(NoProduct, "No column with a product, a department or a date was found. Choose the column that says what each amount is for.")
	}
	t.settleCost()
	from, to := t.settleDates()

	rep := Report{Kind: DailyTotals, Sheet: s.Name, NetIncludesTax: t.by == byTotal}
	switch {
	case product && t.has(FieldReceipt):
		rep.Kind = Transactions
	case product || !t.has(FieldDate):
		rep.Kind = ItemSales
	}
	if !product {
		if q := t.score[FieldQty]; q > 0 && q < 90 {
			delete(t.col, FieldQty) // "Count" by day is of receipts, more often than not
		}
	}
	w := walk{t: t, rep: &rep, product: product, groups: map[string]bool{}}
	w.run()
	if len(rep.Lines) == 0 {
		return Report{}, problem(NoRows, "The columns were found, but no row under them is a sale. Check that the report covers days with sales, or choose the columns yourself.")
	}
	w.finish()

	rep.Columns, rep.Ignored = t.columns()
	for _, l := range rep.Lines {
		if !l.Date.IsZero() {
			rep.From, rep.To = widen(rep.From, rep.To, l.Date)
		}
	}
	if rep.From.IsZero() {
		rep.From, rep.To = from, to
	}
	rep.Notes = t.notes
	return rep, nil
}

// Reasons for leaving a row out.
const (
	whyHeading  = "The column headings again."
	whyOther    = "Part of another table in the file."
	whyNote     = "A heading or a note, not a sale."
	whyTotal    = "A total, so it was not counted as a sale."
	whyNoAmount = "It has no sales amount."
	whyBroken   = "Its sales amount can't be read as a number."
	whyFormula  = "Its amount is a formula without a saved result. Open the file in Excel, save it and upload it again."
	whyNothing  = "Nothing was sold."
	whyVoid     = "It was voided or canceled."
	whyRefunded = "The sale was refunded later."
	whyNoSale   = "It is not a sale: the drawer was opened, or money was moved."
	whyPayment  = "It is a payment, not a product."
	whyTax      = "It is tax, not a product."
	whyTip      = "It is a tip, not a product."
	whyNoDate   = "It has no date that can be read."
	whyNoName   = "It has an amount, but no product."
	whyShifted  = "It has more values than there are columns, so they can't be told apart."
	whyJoined   = "A stray quotation mark joined several rows into one."
)

// walk goes over the rows under the headings once.
type walk struct {
	t       *table
	rep     *Report
	product bool

	width     int             // cells on a line of a CSV file, 0 when lines differ
	other     bool            // inside another table
	section   string          // the department named on a row of its own
	sections  bool            // some lines have theirs from there
	groups    map[string]bool // departments seen, in lower case
	all, part int64           // sales so far, and since the last subtotal
	partLines int
	coded     int // lines with a code
	stated    *int64
	statedAt  int  // how many lines came before it
	grand     bool // it is from a row that says grand total
	looked    int  // rows checked for being other headings
	lost      int  // codes a spreadsheet cut short
	noDate    int
	noQty     int
	odd       []string // unknown sale types
	backward  int      // lines with a negative quantity and a positive amount
	forward   int
}

func (w *walk) skip(r *sheetimport.Row, why string) {
	w.rep.Skipped = append(w.rep.Skipped, Skipped{r.Line, why})
}

func (w *walk) run() {
	t := w.t
	widths, most := map[int]int{}, 0
	for i := range t.body {
		n := t.body[i].Width
		if widths[n]++; n > 0 && widths[n] > most {
			most, w.width = widths[n], n
		}
	}
	if most*2 <= len(t.body) || t.head >= 0 && w.width > 0 && w.width < t.all[t.head].Width {
		w.width = 0
	}
	for i := range t.body {
		w.row(&t.body[i])
	}
}

func (w *walk) row(r *sheetimport.Row) {
	t := w.t
	switch same, other := w.heading(r); {
	case same:
		w.other = false
		w.skip(r, whyHeading)
		return
	case other:
		if !w.other {
			t.note("Another table starts on row %d. It was not read.", r.Line)
		}
		w.other = true
	}
	switch {
	case w.other:
		w.skip(r, whyOther)
		return
	case w.width > 2 && r.Joined >= w.width-1:
		w.skip(r, whyJoined)
		return
	case w.width > 0 && len(r.Cells) > w.width:
		w.skip(r, whyShifted)
		return
	}

	net, how := t.sales(r)
	code, lost := "", false
	if i, ok := t.col[FieldCode]; ok {
		code, lost = readCode(at(r, i), stored(r, i))
	}
	name := oneLine(t.text(r, FieldName))
	if strings.HasPrefix(name, "#") && (name == "#N/A" || strings.HasSuffix(name, "!") || strings.HasSuffix(name, "?")) {
		name = "" // an Excel error
	}
	category := oneLine(t.text(r, FieldCategory))

	id := code
	if lost {
		id = t.text(r, FieldCode)
	}

	if how == blank {
		if w.group(r) {
			w.skip(r, whyNote)
			return
		}
		if w.total(r, id, name, 0, false) != 0 {
			w.skip(r, whyTotal)
			return
		}
		if w.filled(r) == 1 && len(w.groups) < 5000 {
			// "Drinks" on a row of its own: "Drinks Total" may follow.
			for _, c := range r.Cells {
				w.groups[strings.ToLower(oneLine(c))] = c != ""
			}
		}
		if w.filled(r) <= 1 || id == "" && name == "" {
			w.skip(r, whyNote)
		} else {
			w.skip(r, whyNoAmount)
		}
		return
	}
	if kind := w.total(r, id, name, net, how == good); kind != 0 {
		if receipt := t.text(r, FieldReceipt); how == good && kind != 's' && (receipt == "" || totalWord(receipt)) {
			w.state(net, kind == 'g')
		}
		w.part, w.partLines = 0, 0
		w.skip(r, whyTotal)
		return
	}
	if how == broken {
		switch {
		case slices.Contains(r.Cells, sheetimport.NoFormulaValue):
			w.skip(r, whyFormula)
		default:
			w.skip(r, whyBroken)
		}
		return
	}

	qty, how := t.quantity(r)
	if how == broken {
		w.noQty++
	}
	tax, _ := t.tax(r)

	// What kind of row is it?
	back := false
	if i, ok := t.col[FieldType]; ok {
		s := at(r, i)
		kind := saleType(s)
		if f := t.info[i].flag; f == "void" || f == "refund" {
			kind = flagged(s, f)
		} else if f == "status" && kind == refunded {
			if kind = sold; net > 0 {
				kind = refundedLater
			}
		}
		switch kind {
		case voided:
			w.skip(r, whyVoid)
			return
		case refundedLater:
			w.skip(r, whyRefunded)
			return
		case notASale:
			w.skip(r, whyNoSale)
			return
		case refunded:
			back = true
		case unknownType:
			if s != "" && len(w.odd) < 3 && !slices.Contains(w.odd, short(s)) && !personal(s) {
				w.odd = append(w.odd, short(s))
			}
		}
	}
	if id == "" {
		if why := lineWords(name); why != "" {
			w.skip(r, why)
			return
		}
	}

	var date time.Time
	if i, ok := t.col[FieldDate]; ok {
		if d, ok := readDate(at(r, i), t.opt.Location); ok {
			if v, ok := d.at(t.dayFirst, t.place()); ok {
				date = v
			}
		}
		if date.IsZero() && w.rep.Kind == DailyTotals {
			w.skip(r, whyNoDate)
			return
		}
	}
	switch {
	case w.product && id == "" && name == "":
		if w.rep.Kind == Transactions && category != "" && t.text(r, FieldReceipt) != "" {
			break // rung up on a department key
		}
		w.skip(r, whyNoName)
		return
	case !w.product && w.rep.Kind == ItemSales && category == "":
		w.skip(r, whyNoName)
		return
	case net == 0 && qty == 0 && w.rep.Kind != DailyTotals:
		w.skip(r, whyNothing)
		return
	}
	if t.has(FieldDate) && date.IsZero() {
		w.noDate++
	}

	if back && net > 0 {
		net = -net
	}
	switch {
	case net < 0 && qty > 0 && (back || !w.rebate(name)):
		qty = -qty
	case net > 0 && qty < 0:
		w.backward++
	case net > 0 && qty > 0:
		w.forward++
	}
	if back && qty > 0 {
		qty = -qty
	}
	if net < 0 && tax > 0 {
		tax = -tax
	}
	line := Line{
		Row: r.Line, Date: date, Code: code, Name: withoutCards(name), Category: category,
		Receipt: oneLine(t.text(r, FieldReceipt)), QtyMilli: qty, NetCents: net, TaxCents: tax,
		CostCents: t.cost(r, qty, net < 0 || net == 0 && (back || qty < 0)),
	}
	if personal(line.Receipt) && masked(line.Receipt) {
		line.Receipt = ""
	}
	if lost {
		w.lost++
	}
	if line.Category == "" && !t.has(FieldCategory) && w.section != "" {
		line.Category, w.sections = w.section, true
	}
	if line.Category != "" && len(w.groups) < 5000 {
		w.groups[strings.ToLower(line.Category)] = true
	}
	if code != "" {
		w.coded++
	}
	w.all, w.part, w.partLines = w.all+net, w.part+net, w.partLines+1
	w.rep.Lines = append(w.rep.Lines, line)
}

func (w *walk) filled(r *sheetimport.Row) (n int) {
	for _, c := range r.Cells {
		if c != "" {
			n++
		}
	}
	return n
}

// unnamed says that a row has nothing that says what it is.
func (w *walk) unnamed(code, name string, r *sheetimport.Row) bool {
	return code == "" && name == "" && w.t.text(r, FieldCategory) == "" && w.t.text(r, FieldDate) == "" && w.t.text(r, FieldReceipt) == ""
}

// heading says that a row is this table's headings again, as at the top of
// every printed page, or the headings of another table.
func (w *walk) heading(r *sheetimport.Row) (same, other bool) {
	t := w.t
	if t.head < 0 || len(r.Cells) < 2 {
		return false, false
	}
	for i := t.headTop; i <= t.head; i++ {
		if slices.EqualFunc(r.Cells, t.all[i].Cells, strings.EqualFold) {
			return true, false
		}
	}
	// Cheap tests first: a row with an amount where amounts go is a line.
	if _, how := t.sales(r); how == good || w.other || w.looked > 500 {
		return false, false
	}
	w.looked++
	info, score := headingRow(r.Cells)
	if score < 4 {
		return false, false
	}
	named, filled := 0, 0
	for i, h := range info {
		if r.Cells[i] != "" {
			filled++
			if len(h.may) > 0 || h.private || h.familiar {
				named++
			}
		}
	}
	return false, named*3 >= filled*2
}

// group reads a row such as "Department: Snacks" that names what follows.
func (w *walk) group(r *sheetimport.Row) bool {
	var s []string
	for _, c := range r.Cells {
		if c != "" {
			if s = append(s, c); len(s) > 3 {
				return false
			}
		}
	}
	if len(s) == 0 {
		return false
	}
	label, rest, ok := strings.Cut(s[0], ":")
	if !ok || strings.TrimSpace(rest) == "" {
		if len(s) < 2 {
			return false
		}
		rest = strings.Join(s[1:], " ")
	}
	if words := words(label); len(words) != 1 || words[0] != "dept" && words[0] != "category" {
		return false
	}
	w.section = oneLine(strings.TrimSpace(rest))
	w.part, w.partLines = 0, 0
	return true
}

// total says whether a row is a total: 'g' of the whole report, 't' of what
// isn't said, 's' of a part of it, 0 for no total. A product may have the
// word in its name, so "Colgate Total" is a total only if something else
// says so. known says that the row's sales, net, could be read.
func (w *walk) total(r *sheetimport.Row, code, name string, net int64, known bool) byte {
	t := w.t
	i, hasCode := t.col[FieldCode]
	if hasCode && code != "" && strings.ContainsAny(code, "0123456789") && !totalWord(at(r, i)) {
		return 0
	}
	maybe, rest := false, ""
	for _, c := range r.Cells {
		if len(c) > 120 || !totalWord(c) || name != "" && c != t.text(r, FieldName) && c != r.Cells[0] {
			continue
		}
		switch kind, of := totalLabel(c); kind {
		case 'm':
			maybe, rest = true, of
		case 0:
		default:
			return kind
		}
	}
	switch _, how := t.number(r, FieldPrice); {
	case !maybe && known && w.unnamed(code, name, r):
		return 't' // only amounts
	case !maybe && known && w.product && code == "" && name == "" && w.partLines > 0 && near(net, w.part):
		return 's' // a department's name and what it adds up to
	case !maybe:
		return 0
	case name == "" && w.product:
		return 's'
	case how == good:
		return 0 // a product has a price, a total doesn't
	case w.groups[strings.ToLower(rest)], w.section != "" && strings.EqualFold(rest, w.section),
		hasCode && w.coded*2 > len(w.rep.Lines),
		known && w.partLines > 1 && near(net, w.part),
		w.rep.Kind == DailyTotals:
		return 's'
	}
	return 0
}

// state keeps the report's own total: the last row that says so, but not
// the total of one department or receipt.
func (w *walk) state(net int64, grand bool) {
	switch {
	case w.grand && !grand:
		return
	case !grand && w.part != w.all && !near(net, w.all) && abs(net-w.all) >= abs(net-w.part):
		return
	}
	w.stated, w.statedAt, w.grand = &net, len(w.rep.Lines), grand
}

func totalWord(s string) bool {
	for i := 0; i+3 <= len(s); i++ {
		if c := s[i] | 0x20; c == 't' {
			if i+5 <= len(s) && strings.EqualFold(s[i:i+5], "total") || strings.EqualFold(s[i:i+3], "ttl") {
				return true
			}
		}
	}
	return false
}

var (
	grandWords = set("grand report overall final company")
	wholeWords = set("grand report overall final company all net sales gross amount for the of")
	partWords  = set("sub store week month subtotal page department dept category group class section day daily date shift receipt transaction order ticket invoice register item by")
	countWords = set("item items row rows record records product products line lines count qty")
)

// totalLabel reads the words of a cell with "total" in it: 'g' the total of
// the whole report, 't' a total of what isn't said, 's' of a part, 'm' maybe
// a total, of rest.
func totalLabel(s string) (kind byte, rest string) {
	parts := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return strings.ContainsRune(" :-–—*.=()/#_\t\n", r) })
	var others []string
	at, part, counted := -1, false, false
	for i, p := range parts {
		switch {
		case p == "total" || p == "totals" || p == "ttl" || p == "subtotal" || p == "subtotals":
			if at < 0 {
				at = i
			}
			part = part || strings.HasPrefix(p, "sub")
		case all(p):
			counted = true
		default:
			others = append(others, p)
		}
	}
	if at < 0 {
		return 0, ""
	}
	if part {
		return 's', ""
	}
	whole, piece, counts, grand := true, true, true, false
	for _, o := range others {
		whole = whole && wholeWords[o]
		piece = piece && (partWords[o] || wholeWords[o])
		counts = counts && countWords[o]
		grand = grand || grandWords[o]
	}
	switch {
	case grand && whole:
		return 'g', ""
	case whole && !counted, counted && counts:
		return 't', ""
	case piece:
		return 's', ""
	case at+1 < len(parts) && parts[at+1] == "for", strings.Contains(strings.ToLower(s), "total:"), strings.Contains(strings.ToLower(s), "totals:"):
		return 's', ""
	case at == 0 || at == len(parts)-1:
		return 'm', strings.Join(others, " ")
	}
	return 0, ""
}

// rebate says that a negative line is money off, not a product returned.
func (w *walk) rebate(name string) bool {
	for _, p := range words(name) {
		switch p {
		case "discount", "rebate", "coupons", "off", "savings", "reward", "rewards", "loyalty":
			return true
		}
	}
	return false
}

type saleKind int

const (
	unknownType saleKind = iota
	sold
	refunded
	refundedLater
	voided
	notASale
)

// saleType reads the type or status of a row.
func saleType(s string) saleKind {
	if len(s) > 60 {
		return unknownType
	}
	s = strings.ToLower(strings.TrimSpace(s))
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(s, w) })
	}
	switch {
	case s == "":
		return unknownType
	case has("void", "cancel", "abort", "suspend", "training", "declined", "failed"):
		return voided
	case has("no sale", "nosale", "no-sale", "open drawer", "drawer", "payout", "pay out", "paid out", "paid in", "pay in", "cash drop", "safe drop", "payment", "tender", "deposit", "withdraw", "price check"),
		s == "tax", s == "sales tax", s == "tip", s == "drop", s == "loan", s == "pickup":
		return notASale
	case has("partial"):
		return unknownType
	case has("refund", "return", "credit memo", "reversal", "chargeback"), s == "r":
		return refunded
	case has("sale", "sold", "purchase", "complete", "paid", "exchange", "closed", "fulfilled", "settled"), s == "s", s == "item", s == "normal", s == "ok":
		return sold
	}
	return unknownType
}

// flagged reads a column of yes and no named Void or Refund.
func flagged(s, flag string) saleKind {
	switch strings.ToLower(s) {
	case "", "n", "no", "false", "0", "-":
		return sold
	}
	if flag == "void" {
		return voided
	}
	return refunded
}

// lineWords says why a line without a code is no product, going by its
// whole name: payments and tax are printed among the items of a receipt.
func lineWords(name string) string {
	if masked(name) {
		return whyPayment
	}
	n := strings.ToLower(strings.Trim(name, " *:-."))
	switch n {
	case "cash", "change", "change due", "credit", "credit card", "debit", "debit card", "visa", "mastercard", "amex", "american express", "discover", "check", "ebt", "tender", "amount tendered", "cash tendered", "payment", "balance due", "amount due":
		return whyPayment
	case "tax", "sales tax", "taxes", "state tax", "city tax", "county tax", "vat", "gst":
		return whyTax
	case "tip", "tips", "gratuity":
		return whyTip
	case "no sale", "nosale", "paid out", "payout", "paid in", "cash drop", "safe drop", "open drawer":
		return whyNoSale
	case "average", "avg", "count", "item count", "number of items":
		return whyTotal
	case "void", "voided":
		return whyVoid
	}
	if strings.HasPrefix(n, "void ") || strings.HasPrefix(n, "voided ") || strings.HasPrefix(n, "void:") || strings.HasPrefix(n, "void-") {
		return whyVoid
	}
	return ""
}

// finish settles what only shows once all the rows are read.
func (w *walk) finish() {
	t, rep := w.t, w.rep
	switch {
	case w.backward > w.forward:
		for i := range rep.Lines {
			l := &rep.Lines[i]
			switch {
			case l.NetCents > 0:
				l.QtyMilli = abs(l.QtyMilli)
			case l.NetCents == 0:
				l.QtyMilli = -l.QtyMilli
			}
		}
		t.note("The report writes what was sold as a negative quantity. It was turned around.")
	case w.backward > 0:
		// The quantity says it came back, so the money did too.
		for i := range rep.Lines {
			if l := &rep.Lines[i]; l.QtyMilli < 0 && l.NetCents > 0 {
				l.NetCents, l.TaxCents = -l.NetCents, -abs(l.TaxCents)
				if l.CostCents != nil {
					*l.CostCents = -abs(*l.CostCents)
				}
			}
		}
	}
	// Without the word "grand", a total with more sales after it is only of
	// a part, unless it comes to all of them.
	if w.stated != nil && (w.grand || w.statedAt == len(rep.Lines) || near(*w.stated, w.all)) {
		rep.StatedNetCents = w.stated
	}

	if rep.Kind == ItemSales && t.has(FieldDate) && w.repeats() {
		rep.Kind = Transactions
	}
	if w.lost > 0 {
		t.note("%s cut short by a spreadsheet, as in 1.23457E+11, so %s left out. Export the report again and upload it without opening it in Excel first.",
			many(w.lost, "barcode was", "barcodes were"), oneOr(w.lost, "it was", "they were"))
	}
	if w.noDate > 0 {
		t.note("%s no date that can be read. The sales are counted, but not on a day.", many(w.noDate, "row has", "rows have"))
	}
	if w.noQty > 0 {
		t.note("%s a quantity that can't be read. The sales are counted without it.", many(w.noQty, "row has", "rows have"))
	}
	if len(w.odd) > 0 {
		t.note("Rows with the type %q were counted as sales.", strings.Join(w.odd, ", "))
	}
	if w.sections {
		t.note("Departments were taken from the headings between the rows.")
	}
	if !w.product {
		switch {
		case t.has(FieldReceipt):
			t.note("The report has one row for each receipt and no products.")
		case rep.Kind == ItemSales:
			t.note("The report has one row for each department and no products.")
		}
	}
	if t.has(FieldUnitCost) && !t.has(FieldCost) && !t.has(FieldQty) {
		t.note("The file has the cost of one unit but no quantity, so the cost of the sales is not known.")
	}
}

// repeats says that a product is on more than one row of the same day.
func (w *walk) repeats() bool {
	type key struct {
		day        time.Time
		code, name string
	}
	seen := make(map[key]bool, len(w.rep.Lines))
	for _, l := range w.rep.Lines {
		k := key{l.Date, l.Code, l.Name}
		if seen[k] {
			return true
		}
		seen[k] = true
	}
	return false
}

func oneOr(n int, one, more string) string {
	if n == 1 {
		return one
	}
	return more
}

func many(n int, one, more string) string { return fmt.Sprintf("%d %s", n, oneOr(n, one, more)) }
