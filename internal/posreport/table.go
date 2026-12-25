package posreport

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"aumkeeper/internal/sheetimport"
)

const (
	headingRows = 60  // how far down the headings are looked for
	sampleRows  = 500 // how many rows settle what a column holds
	cent        = 1   // how far an amount may be off by rounding
)

// saleBy is how the sales before tax are worked out from the columns.
type saleBy int

const (
	byNothing      saleBy = iota
	byNet                 // a column has it
	byGross               // gross minus discount
	byPrice               // quantity x price, minus discount
	byTotalLessTax        // total minus tax
	byTotal               // total, tax included or not known
)

// table is one worksheet on its way to becoming a Report.
type table struct {
	opt      Options
	sheet    string
	all      []sheetimport.Row
	head     int // index of the (last) heading row in all, -1 for none
	headTop  int // index of the first heading row, when there are two
	found    bool
	headers  []string
	info     []heading
	body     []sheetimport.Row
	col      map[Field]int
	score    map[Field]int
	chosen   map[Field]bool // by the owner
	taxes    []int          // the tax columns, more than one for "Tax 1", "Tax 2"
	comma    bool           // decimals come after a comma
	negative bool           // discounts are written as negative amounts
	dayFirst bool
	example  string // a date that could be month first or day first
	by       saleBy
	back     int // the refunds column taken off the gross sales, -1 for none
	notes    []string
	cautions []string
	// unsure, noDiscounts and taxUnclear end up in the Report.
	unsure, noDiscounts, taxUnclear bool
	missing                         string // why no column is the sales, when that is known
}

// caution is a note that belongs beside the figures.
func (t *table) caution(format string, a ...any) {
	if s := fmt.Sprintf(format, a...); !slices.Contains(t.cautions, s) {
		t.cautions = append(t.cautions, s)
	}
}

// doubt is a caution about something that could make a profit look better
// than it was.
func (t *table) doubt(format string, a ...any) {
	t.caution(format, a...)
	t.unsure = true
}

func (t *table) note(format string, a ...any) {
	if s := fmt.Sprintf(format, a...); !slices.Contains(t.notes, s) {
		t.notes = append(t.notes, s)
	}
}

func (t *table) has(f Field) bool { _, ok := t.col[f]; return ok }

// text is the cell of a field in a row, "" when there is none.
func (t *table) text(r *sheetimport.Row, f Field) string {
	if i, ok := t.col[f]; ok {
		return at(r, i)
	}
	return ""
}

func at(r *sheetimport.Row, i int) string {
	if i >= 0 && i < len(r.Cells) {
		return r.Cells[i]
	}
	return ""
}

func stored(r *sheetimport.Row, i int) bool { return i >= 0 && i < len(r.Numbers) && r.Numbers[i] }

func (t *table) numberAt(r *sheetimport.Row, i int, quantity bool) (number, reading) {
	return readNumber(at(r, i), t.comma && !stored(r, i), quantity)
}

func (t *table) number(r *sheetimport.Row, f Field) (number, reading) {
	if i, ok := t.col[f]; ok {
		return t.numberAt(r, i, f == FieldQty)
	}
	return number{}, blank
}

// money is the amount of a field in cents.
func (t *table) money(r *sheetimport.Row, f Field) (int64, reading) {
	n, how := t.number(r, f)
	return t.cents(n, how)
}

func (t *table) cents(n number, how reading) (int64, reading) {
	if how != good {
		return 0, how
	}
	c, ok := n.to(t.opt.Exponent)
	if !ok {
		return 0, broken
	}
	return c, good
}

func (t *table) quantity(r *sheetimport.Row) (int64, reading) {
	n, how := t.number(r, FieldQty)
	if how != good {
		return 0, how
	}
	q, ok := n.to(3)
	if !ok {
		return 0, broken
	}
	return q, good
}

// findHeadings looks for the row that names the columns by what the words
// mean, on one row or over two.
func (t *table) findHeadings() {
	t.head, t.headTop = -1, -1
	best, guess := 0, -1
	var before []string // the row above, when it could be half a heading
	above := 0
	for i := range t.all[:min(len(t.all), headingRows)] {
		cells := t.all[i].Cells
		info, score := headingRow(cells)
		if score > best {
			best, t.head, t.headTop, t.headers, t.info = score, i, i, cells, info
		}
		if info == nil { // numbers or a title
			if guess < 0 && i > 0 && before != nil {
				guess = i - 1
			}
			before, above = nil, 0
			continue
		}
		if before != nil {
			both := make([]string, max(len(before), len(cells)))
			for j := range both {
				a, b := "", ""
				if j < len(before) {
					a = before[j]
				}
				if j < len(cells) {
					b = cells[j]
				}
				both[j] = strings.TrimSpace(a + " " + b)
			}
			if info, joined := headingRow(both); joined > max(best, score, above) {
				best, t.head, t.headTop, t.headers, t.info = joined, i, i-1, both, info
			}
		}
		before, above = cells, score
	}
	t.found = best >= 3
	if !t.found {
		// Not headings we know, but the row above the first numbers may
		// still name the columns for the owner.
		t.head, t.headTop, t.headers, t.info = guess, guess, nil, nil
		if guess >= 0 {
			t.headers = t.all[guess].Cells
			t.info = classifyRow(t.headers)
		}
	}
	t.body = t.all[t.head+1:]
	wide := len(t.headers)
	for i := range t.body {
		wide = max(wide, len(t.body[i].Cells))
	}
	t.headers = append(slices.Clone(t.headers), make([]string, wide-len(t.headers))...)
	t.info = append(slices.Clone(t.info), make([]heading, wide-len(t.info))...)
}

// facts are what the first rows of a column hold.
type facts struct {
	filled, numbers, digits, codes, dates, people, types, flags int
}

func (t *table) facts(i int) (f facts) {
	for j := range t.body[:min(len(t.body), sampleRows)] {
		r := &t.body[j]
		s := at(r, i)
		if s == "" || len(r.Cells) < 2 {
			continue
		}
		f.filled++
		if _, how := t.numberAt(r, i, false); how != broken {
			f.numbers++
		} else if _, how := t.numberAt(r, i, true); how == good {
			f.numbers++
		}
		if all(s) {
			f.digits++
		}
		if len(s) <= 40 && !strings.Contains(s, " ") && strings.ContainsAny(s, "0123456789") {
			f.codes++
		}
		if _, ok := readDate(s, nil); ok {
			f.dates++
		}
		if personal(s) {
			f.people++
		}
		if saleType(s) != unknownType {
			f.types++
		}
		switch strings.ToLower(s) {
		case "y", "n", "yes", "no", "true", "false", "x", "void", "voided", "refund", "return":
			f.flags++
		}
	}
	return f
}

// decimals decides whether the file writes 12,50 or 12.50: a comma only
// when values show it and next to none show a dot.
func (t *table) decimals() {
	commas, dots := 0, 0
	for i, h := range t.info {
		counts, quantity := false, false
		for _, m := range h.may {
			switch m.field {
			case FieldQty:
				counts, quantity = true, true
			case FieldPrice, FieldNet, FieldGross, FieldDiscount, FieldTax, FieldTotal, FieldCost, FieldUnitCost:
				counts = true
			}
		}
		for f, c := range t.opt.Columns {
			if c == i && f != FieldDate && f != FieldReceipt && f != FieldCode && f != FieldName && f != FieldCategory && f != FieldType {
				counts, quantity = true, f == FieldQty
			}
		}
		if !counts {
			continue
		}
		for j := range t.body[:min(len(t.body), 2000)] {
			if r := &t.body[j]; !stored(r, i) {
				switch decimalSign(at(r, i), quantity) {
				case ',':
					commas++
				case '.':
					dots++
				}
			}
		}
	}
	if t.comma = commas > 20*dots; t.comma {
		t.note("Amounts were read with a comma before the cents, as in 12,50.")
	}
}

// pick gives each field its column: the owner's answers first, then the
// headings by how sure they are, checked against what the rows hold.
func (t *table) pick() {
	t.col, t.score, t.chosen = map[Field]int{}, map[Field]int{}, map[Field]bool{}
	taken := map[int]bool{}
	known := make([]facts, len(t.info))
	for i := range t.info {
		if t.headers[i] != "" || t.owned(i) {
			known[i] = t.facts(i)
			if known[i].people*2 > known[i].filled {
				t.info[i].private, t.info[i].may = true, nil
			}
		}
	}
	for _, f := range slices.Sorted(maps.Keys(t.opt.Columns)) {
		i := t.opt.Columns[f]
		switch {
		case i < 0:
			t.chosen[f] = true // the owner says there is none
		case i >= len(t.info):
			t.note("The file has no column %d, so your choice for %s was not used.", i+1, f)
		case t.info[i].private:
			t.note("The column %q holds details of people or cards, so it is not read.", t.header(i))
		default:
			t.chosen[f], t.col[f], t.score[f], taken[i] = true, i, 1000, true
		}
	}

	// Seen from all the headings together.
	product, qty, contact, customer := false, false, false, false
	receipt := t.has(FieldReceipt)
	for i, h := range t.info {
		contact = contact || h.contact
		customer = customer || h.private && !h.contact
		for _, m := range h.may {
			switch m.field {
			case FieldName, FieldCode:
				product = product || !h.bare && known[i].filled > 0
			case FieldQty:
				qty = qty || known[i].numbers > 0
			case FieldReceipt:
				receipt = true
			}
		}
	}

	type option struct {
		candidate
		at int
	}
	var options []option
	for i, h := range t.info {
		k := known[i]
		item := len(h.may) == 2 && h.may[0].field == FieldName && h.may[1].field == FieldCode
		coded := k.codes*5 > k.filled*4
		for _, m := range h.may {
			ok := true
			switch m.field {
			case FieldDate:
				ok = k.dates*2 >= k.filled
			case FieldType:
				switch {
				case h.flag == "void" || h.flag == "refund":
					ok = k.flags*2 > k.filled
				case m.score < 100:
					ok = k.types*2 > k.filled
				}
			case FieldName:
				ok = !(item && coded) && !(m.score == 50 && k.digits*2 > k.filled)
				if h.bare && (receipt && !qty || contact && !customer) {
					ok = false // whose name is it?
				}
			case FieldCode:
				if item {
					ok = coded
				}
			case FieldReceipt, FieldCategory:
			default:
				ok = k.numbers*2 >= k.filled && !(h.receipt && product)
			}
			if !ok || t.chosen[m.field] || taken[i] {
				continue
			}
			if k.filled == 0 {
				m.score -= 40
			}
			if m.score > 0 {
				options = append(options, option{m, i})
			}
		}
	}
	slices.SortStableFunc(options, func(a, b option) int { return cmp.Compare(b.score, a.score) })
	for _, o := range options {
		if !t.has(o.field) && !taken[o.at] {
			t.col[o.field], t.score[o.field], taken[o.at] = o.at, o.score, true
		}
	}

	if i, ok := t.col[FieldTax]; ok {
		t.taxes = []int{i}
		for _, o := range options {
			if o.field == FieldTax && !taken[o.at] && t.part(i) && t.part(o.at) && !strings.EqualFold(t.headers[o.at], t.headers[i]) {
				t.taxes, taken[o.at] = append(t.taxes, o.at), true
			}
		}
	}
}

func (t *table) owned(i int) bool {
	for _, c := range t.opt.Columns {
		if c == i {
			return true
		}
	}
	return false
}

// part says that a tax column is one of several, as Tax 1 or State Tax.
func (t *table) part(i int) bool {
	h := strings.ToLower(t.headers[i])
	for _, w := range []string{"state", "city", "county", "local"} {
		if strings.Contains(h, w) {
			return true
		}
	}
	return strings.ContainsAny(h, "123456789")
}

func (t *table) header(i int) string {
	if i < len(t.headers) && t.headers[i] != "" && !personal(t.headers[i]) {
		return short(t.headers[i])
	}
	return fmt.Sprintf("Column %d", i+1)
}

func (t *table) name(f Field) string { return t.header(t.col[f]) }

func (t *table) move(from, to Field) {
	t.col[to], t.score[to] = t.col[from], t.score[from]
	delete(t.col, from)
}

func (t *table) columns() (used []Column, ignored []string) {
	in := map[int]bool{}
	for f, i := range t.col {
		if f == FieldTax {
			continue
		}
		used, in[i] = append(used, Column{f, t.header(i), i}), true
	}
	if t.has(FieldTax) {
		for _, i := range t.taxes {
			used, in[i] = append(used, Column{FieldTax, t.header(i), i}), true
		}
	}
	slices.SortFunc(used, func(a, b Column) int {
		return cmp.Or(cmp.Compare(a.Index, b.Index), cmp.Compare(a.Field, b.Field))
	})
	for i, h := range t.headers {
		if h != "" && !in[i] {
			ignored = append(ignored, t.header(i))
		}
	}
	return used, ignored
}

func abs(n int64) int64 { return max(n, -n) }

func near(a, b int64) bool { return abs(a-b) <= cent }

// tax adds up the tax columns of a row.
func (t *table) tax(r *sheetimport.Row) (sum int64, how reading) {
	if !t.has(FieldTax) {
		return 0, blank
	}
	for _, i := range t.taxes {
		c, h := t.cents(t.numberAt(r, i, false))
		if h == broken {
			return 0, broken
		}
		if h == good {
			sum, how = sum+c, good
		}
	}
	return sum, how
}

// priced is quantity x price.
func (t *table) priced(r *sheetimport.Row) (int64, reading) {
	q, how := t.quantity(r)
	p, how2 := t.number(r, FieldPrice)
	if how := worse(how, how2); how != good {
		return 0, how
	}
	c, ok := times(p, q, 3, t.opt.Exponent)
	if !ok {
		return 0, broken
	}
	return c, good
}

// worse is what two values together come to.
func worse(a, b reading) reading {
	switch {
	case a == broken || b == broken:
		return broken
	case a == blank || b == blank:
		return blank
	}
	return good
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// less takes a discount off an amount, whichever sign the file gives it.
func (t *table) less(amount, discount int64) int64 {
	if t.negative {
		discount = -discount
	}
	if amount < 0 && discount > 0 {
		discount = -discount // a refund gives the discount back
	}
	return amount - discount
}

// settleSales decides how the sales before tax are worked out.
func (t *table) settleSales() {
	sample := t.body[:min(len(t.body), sampleRows)]
	t.back = -1
	t.dropReceiptTotals()
	t.settleParts(sample)
	below, above := 0, 0
	for i := range sample {
		if d, how := t.money(&sample[i], FieldDiscount); how == good && d < 0 {
			below++
		} else if d > 0 {
			above++
		}
	}
	t.negative = below > above

	if i, ok := t.col[FieldNet]; ok && !t.chosen[FieldNet] {
		for j := i + 1; j < len(t.headers); j++ {
			if strings.EqualFold(t.headers[j], t.headers[i]) && t.filled(sample, j) {
				t.doubt("The file has more than one column named %q, perhaps for two periods. The first was read.", t.header(i))
				break
			}
		}
	}

	perItem := t.has(FieldQty) && t.has(FieldPrice)
	_, netChosen := t.opt.Columns[FieldNet]
	if t.has(FieldNet) && t.score[FieldNet] < 90 && !netChosen {
		// "Total Sales" or "Amount": with the tax in it, or not?
		with, without, more, same, empty, rows := 0, 0, 0, 0, 0, 0
		for i := range sample {
			r := &sample[i]
			if tax, how := t.tax(r); how == good && abs(tax) > cent && t.has(FieldTotal) {
				// Another column has the tax in it for certain.
				v, how := t.money(r, FieldNet)
				total, how2 := t.money(r, FieldTotal)
				switch {
				case how != good || how2 != good:
				case near(abs(v), abs(total)-abs(tax)):
					without++
				case near(v, total):
					with++
				}
			}
			base, how := t.money(r, FieldGross)
			if how != good && perItem {
				base, how = t.priced(r)
			}
			if how != good {
				continue
			}
			rows++
			v, how := t.money(r, FieldNet)
			if how != good {
				empty++
				continue
			}
			d, _ := t.money(r, FieldDiscount)
			after := t.less(base, d)
			tax, _ := t.tax(r)
			switch {
			case near(v, after):
				same++
				if abs(tax) > cent {
					without++
				}
			case tax != 0 && near(abs(v), abs(after)+abs(tax)):
				with++
			case abs(v) > abs(base)+cent:
				more++
			}
		}
		switch {
		case with > without && !t.has(FieldTotal):
			t.move(FieldNet, FieldTotal)
		case with > without:
			delete(t.col, FieldNet) // the total less the tax is before tax
		case t.has(FieldReceipt) && perItem && (more*4 > rows || empty*2 > rows), perItem && more > 0 && empty > 0:
			delete(t.col, FieldNet) // the whole receipt's, repeated on its lines
		case with+without+same == 0 && t.score[FieldNet] <= 80 && (t.has(FieldTax) || slices.Contains(words(t.name(FieldNet)), "total")):
			t.taxUnclear = true
			t.doubt("The file doesn't say whether %q includes the tax. It was read as sales before tax. If the tax is in it, sales and profit are too high.", t.name(FieldNet))
		}
	}

	lessTax := false
	if _, mine := t.opt.Columns[FieldTotal]; !t.has(FieldNet) && t.has(FieldTotal) && perItem && !mine {
		// A total that never passes quantity x price has no tax in it, and
		// one that is lower has a discount taken off.
		same, lower, higher, lowerNet, higherNet := 0, 0, 0, 0, 0
		for i := range sample {
			r := &sample[i]
			p, how := t.priced(r)
			v, how2 := t.money(r, FieldTotal)
			if how != good || how2 != good || p == 0 {
				continue
			}
			d, _ := t.money(r, FieldDiscount)
			p = t.less(p, d)
			tax, _ := t.tax(r)
			compare := func(v int64, lower, higher *int) {
				if near(v, p) {
					return
				}
				if abs(v) < abs(p) {
					*lower++
				} else {
					*higher++
				}
			}
			compare(v, &lower, &higher)
			compare(abs(v)-abs(tax), &lowerNet, &higherNet)
			if near(v, p) && (tax != 0 || !t.has(FieldTax)) {
				same++
			}
		}
		switch {
		case higher == 0 && (same > 0 || !t.has(FieldTax) && lower > 0):
			t.move(FieldTotal, FieldNet)
			t.note("%q was read as sales before tax, because it is never more than quantity times price.", t.name(FieldNet))
		case t.has(FieldTax) && higherNet == 0 && lowerNet > 0:
			lessTax = true
		}
	}

	if t.has(FieldNet) && !netChosen && !t.has(FieldQty) && t.stockList() {
		t.missing = fmt.Sprintf("This looks like a list of what is on the shelf, not of what was sold. Export a sales report, or choose the column with the sales if %q is not it.", t.name(FieldNet))
		delete(t.col, FieldNet)
		return
	}

	totalLessTax := t.has(FieldTotal) && t.has(FieldTax)
	switch {
	case t.has(FieldNet):
		t.by = byNet
	case t.has(FieldGross) && t.has(FieldDiscount):
		t.by = byGross
		if t.settleRefunds(sample); t.back >= 0 {
			t.note("Sales were worked out as %q minus %q and %q.", t.name(FieldGross), t.name(FieldDiscount), t.header(t.back))
		} else {
			t.note("Sales were worked out as %q minus %q.", t.name(FieldGross), t.name(FieldDiscount))
		}
	case t.has(FieldGross) && !totalLessTax:
		t.by, t.noDiscounts = byGross, true
		t.settleRefunds(sample)
		t.doubt("The file has no discounts column, so sales are %q, before any discounts.", t.name(FieldGross))
		if t.has(FieldTax) && !slices.Contains(words(t.name(FieldGross)), "sales") {
			t.taxUnclear = true
			t.doubt("The file doesn't say whether %q includes the tax. It was read as sales before tax. If the tax is in it, sales and profit are too high.", t.name(FieldGross))
		}
	case perItem && !lessTax && !(t.has(FieldGross) && totalLessTax):
		t.by = byPrice
		if t.has(FieldDiscount) {
			t.note("Sales were worked out as %q times %q, minus %q.", t.name(FieldQty), t.name(FieldPrice), t.name(FieldDiscount))
		} else {
			t.note("Sales were worked out as %q times %q.", t.name(FieldQty), t.name(FieldPrice))
		}
		if !t.has(FieldDate) && !t.has(FieldReceipt) && !t.has(FieldDiscount) && !t.has(FieldTax) && !t.has(FieldTotal) &&
			!slices.ContainsFunc(t.headers, func(h string) bool {
				w := words(h)
				return slices.Contains(w, "sold") || slices.Contains(w, "sales")
			}) {
			t.doubt("Nothing in the file says that %q is what was sold. If this is a list of products or of stock, these are not sales.", t.name(FieldQty))
		}
	case totalLessTax:
		t.by = byTotalLessTax
		t.note("Sales were worked out as %q minus the tax.", t.name(FieldTotal))
	case t.has(FieldTotal):
		t.by = byTotal
		t.note("The file has only %q and no tax column, so the sales include any tax.", t.name(FieldTotal))
	}
	if t.by == byGross || t.by == byPrice || t.by == byNet && t.score[FieldNet] < 90 {
		if t.by == byGross && slices.Contains(words(t.name(FieldGross)), "price") && t.has(FieldQty) {
			t.doubt("The file doesn't say whether %q is the price of one or of the whole row. It was read as the whole row.", t.name(FieldGross))
		}
		if t.by == byPrice && slices.Contains(words(t.name(FieldPrice)), "net") {
			t.doubt("The file doesn't say whether %q is the price of one or of the whole row. It was read as the price of one.", t.name(FieldPrice))
		}
		if !t.has(FieldDiscount) && t.by != byNet {
			for i, h := range t.info {
				if off := slices.ContainsFunc(h.may, func(m candidate) bool { return m.field == FieldDiscount }); off && !t.chosen[FieldDiscount] && t.filled(sample, i) {
					t.doubt("%q was not taken off the sales, because it is for the whole receipt. So sales and profit are too high.", t.header(i))
				} else if h.rate && t.filled(sample, i) {
					t.doubt("%q was not taken off the sales, so sales and profit are too high. Export the report with the discount as an amount, or with net sales.", t.header(i))
				}
			}
		}
		for _, i := range t.returned(sample, false) {
			if i != t.back {
				t.doubt("The column %q was not taken off the sales. Unless the sales leave it out already, sales and profit are too high.", t.header(i))
			}
		}
	}
	if t.has(FieldQty) && !slices.Contains(words(t.name(FieldQty)), "net") {
		for _, i := range t.returned(sample, true) {
			t.caution("The column %q was not taken off the quantity sold.", t.header(i))
		}
	}
}

// returned lists the columns of refunds that have an amount in them, or
// those of returned units.
func (t *table) returned(sample []sheetimport.Row, units bool) (out []int) {
	kind, typed := t.col[FieldType]
	for i, h := range t.info {
		if h.returns && h.units == units && !(typed && kind == i) && t.filled(sample, i) {
			out = append(out, i)
		}
	}
	return out
}

// filled says that a column has a number other than 0, or a percentage.
func (t *table) filled(sample []sheetimport.Row, i int) bool {
	return slices.ContainsFunc(sample, func(r sheetimport.Row) bool {
		n, how := readNumber(strings.TrimSuffix(at(&r, i), "%"), t.comma && !stored(&r, i), false)
		return how == good && n.mant != 0
	})
}

// stockList says that the headings are about stock and none about selling.
func (t *table) stockList() bool {
	return slices.ContainsFunc(t.info, func(h heading) bool { return h.stock }) &&
		!slices.ContainsFunc(t.headers, func(h string) bool {
			w := words(h)
			return slices.Contains(w, "sold") || slices.Contains(w, "sales") || slices.Contains(w, "net")
		})
}

// settleRefunds takes a column of refunds off the gross sales, unless the
// total less the tax shows that they are off already, or it may be a number
// of refunds rather than an amount.
func (t *table) settleRefunds(sample []sheetimport.Row) {
	back := t.returned(sample, false)
	if len(back) != 1 {
		return // one of two may hold the other
	}
	off, left, money, decimals := 0, 0, t.opt.Exponent == 0, false
	for i := range sample {
		r := &sample[i]
		if n, how := t.number(r, FieldGross); how == good && n.scale > 0 {
			decimals = true
		}
		n, how := t.numberAt(r, back[0], false)
		if how != good || n.mant == 0 {
			continue
		}
		money = money || n.scale > 0 || strings.ContainsFunc(at(r, back[0]), isSymbol)
		gross, how := t.money(r, FieldGross)
		total, how2 := t.money(r, FieldTotal)
		tax, how3 := t.tax(r)
		c, how4 := t.cents(n, good)
		if how != good || how2 != good || how3 != good || how4 != good {
			continue
		}
		d, _ := t.money(r, FieldDiscount)
		if net := t.less(gross, d); near(net-abs(c), total-tax) {
			off++
		} else if near(net, total-tax) {
			left++
		}
	}
	w := words(t.header(back[0]))
	named := slices.Contains(w, "amount") || slices.Contains(w, "sales") || slices.Contains(w, "dollar")
	if left > off || off == 0 && decimals && !money && !named {
		return
	}
	t.back = back[0]
}

// dropReceiptTotals leaves out an amount that belongs to the whole receipt
// but stands on each of its lines: adding it up would count it again for
// every product.
func (t *table) dropReceiptTotals() {
	if !t.has(FieldReceipt) || !t.has(FieldName) && !t.has(FieldCode) {
		return
	}
	for _, f := range []Field{FieldNet, FieldTotal, FieldGross, FieldDiscount} {
		if !t.has(f) || t.chosen[f] || !t.repeated(f) {
			continue
		}
		if f != FieldDiscount { // settleSales speaks of that one
			t.missing = fmt.Sprintf("%q is the same on every row of a receipt, so it looks like the total of the whole receipt. Choose the column that shows what each row sold for, or export sales by product.", t.name(f))
		}
		delete(t.col, f)
	}
}

// repeated says that each receipt with several products has one amount on
// all of its rows, and that it isn't the price of what is on them. Where
// most receipts have the same amount, as in a shop with one price, it proves
// nothing.
func (t *table) repeated(f Field) bool {
	receipts, same, own, priced := 0, 0, 0, 0
	amounts := map[int64]bool{}
	for i := 0; i < len(t.body); {
		first := &t.body[i]
		id, end := t.text(first, FieldReceipt), i+1
		v, how := t.money(first, f)
		alike, others, some := how == good, false, v != 0
		for ; end < len(t.body) && id != "" && t.text(&t.body[end], FieldReceipt) == id; end++ {
			r := &t.body[end]
			next, how := t.money(r, f)
			alike, some = alike && how == good && next == v, some || next != 0
			others = others || t.text(r, FieldName) != t.text(first, FieldName) || t.text(r, FieldCode) != t.text(first, FieldCode)
		}
		if others && some {
			receipts++
			same += btoi(alike)
			amounts[v] = true
			for j := i; j < end; j++ {
				if p, how := t.priced(&t.body[j]); how == good {
					v, _ := t.money(&t.body[j], f)
					d, _ := t.money(&t.body[j], FieldDiscount)
					tax, _ := t.tax(&t.body[j])
					after := abs(p) - abs(d)
					priced++
					own += btoi(near(abs(v), abs(p)) || near(abs(v), after) || near(abs(v), after+abs(tax)))
				}
			}
		}
		i = end
	}
	return receipts > 1 && same == receipts && len(amounts) > 1 && len(amounts)*3 >= min(receipts, 60) && own*2 <= priced
}

// settleParts looks at sales of one kind, as in "Fuel Sales" beside "Inside
// Sales": one of several is not all the sales.
func (t *table) settleParts(sample []sheetimport.Row) {
	c, ok := t.col[FieldNet]
	if !ok || t.chosen[FieldNet] || !t.info[c].part {
		return
	}
	var parts []int
	for i, h := range t.info {
		if h.part && t.facts(i).numbers > 0 {
			parts = append(parts, i)
		}
	}
	if len(parts) < 2 && (!t.has(FieldTotal) || t.score[FieldNet] > 75) {
		return
	}
	delete(t.col, FieldNet)
	if !t.has(FieldTotal) {
		var names []string
		for _, i := range parts[:min(len(parts), 4)] {
			names = append(names, fmt.Sprintf("%q", t.header(i)))
		}
		t.missing = fmt.Sprintf("The sales are split over several columns, such as %s, and no column has them together. Export the report with a column for total or net sales.", strings.Join(names, ", "))
		return
	}
	// A total that is only the parts together has no tax in it.
	rows, equal := 0, 0
	for i := range sample {
		total, how := t.money(&sample[i], FieldTotal)
		if how != good || total == 0 {
			continue
		}
		rows++
		sum := int64(0)
		for _, p := range parts {
			v, _ := t.cents(t.numberAt(&sample[i], p, false))
			sum += v
		}
		equal += btoi(near(sum, total))
	}
	if tax, taxed := t.col[FieldTax]; taxed && rows > 0 && equal == rows && t.facts(tax).numbers > 0 {
		t.move(FieldTotal, FieldNet)
		t.score[FieldNet] = 90
	}
}

// sales works out a row's sales before tax.
func (t *table) sales(r *sheetimport.Row) (int64, reading) {
	switch t.by {
	case byNet:
		return t.money(r, FieldNet)
	case byTotal:
		return t.money(r, FieldTotal)
	case byTotalLessTax:
		v, how := t.money(r, FieldTotal)
		tax, how2 := t.tax(r)
		if how2 == broken {
			how = broken
		}
		if how != good {
			return 0, how
		}
		if v < 0 && tax > 0 {
			tax = -tax
		}
		return v - tax, good
	case byGross, byPrice:
		v, how := t.money(r, FieldGross)
		if t.by == byPrice {
			v, how = t.priced(r)
		}
		d, how2 := t.money(r, FieldDiscount)
		if how2 == broken {
			how = broken
		}
		if how != good {
			return 0, how
		}
		v = t.less(v, d)
		if t.by == byGross && t.back >= 0 {
			back, how := t.cents(t.numberAt(r, t.back, false))
			if how == broken {
				return 0, broken
			}
			v -= abs(back)
		}
		return v, good
	}
	return 0, blank
}

// settleCost decides whether a column named just "Cost" is for one unit or
// for the whole line: by the profit column if there is one, otherwise by
// which gives a believable share of the sales.
func (t *table) settleCost() {
	i, ok := t.col[FieldCost]
	if !ok || !t.info[i].bare || t.chosen[FieldCost] || t.has(FieldUnitCost) || !t.has(FieldQty) {
		return
	}
	profit := slices.IndexFunc(t.info, func(h heading) bool { return h.profit })
	proofLine, proofUnit, line, unit, rows := 0, 0, 0, 0, 0
	for j := range t.body[:min(len(t.body), sampleRows)] {
		r := &t.body[j]
		q, how := t.quantity(r)
		n, how2 := t.number(r, FieldCost)
		net, how3 := t.sales(r)
		if how != good || how2 != good || how3 != good || q == 0 || q == 1000 || net == 0 || n.mant == 0 {
			continue
		}
		whole, ok1 := n.to(t.opt.Exponent)
		each, ok2 := times(n, q, 3, t.opt.Exponent)
		if !ok1 || !ok2 {
			continue
		}
		rows++
		if p, how := t.cents(t.numberAt(r, profit, false)); profit >= 0 && how == good {
			proofLine += btoi(near(abs(net)-abs(whole), abs(p)))
			proofUnit += btoi(near(abs(net)-abs(each), abs(p)))
		}
		believable := func(c int64) int { return btoi(abs(c)*4 >= abs(net) && abs(c) <= abs(net)) }
		line += believable(whole)
		unit += believable(each)
	}
	perUnit := unit > line
	if proofLine != proofUnit {
		perUnit = proofUnit > proofLine
	} else if rows > 0 {
		what := "the whole line"
		if perUnit {
			what = "one unit"
		}
		if both := min(line, unit); both*2 > max(line, unit) {
			t.doubt("The file doesn't say what %q is the cost of. It was read as the cost of %s, but the other could be true as well. Check it against a product you know.", t.header(i), what)
		} else {
			t.note("The file doesn't say what %q is the cost of. It was read as the cost of %s.", t.header(i), what)
		}
	}
	if perUnit {
		t.move(FieldCost, FieldUnitCost)
	}
}

// cost is the cost of the whole line, nil when the row doesn't give one.
// Registers write 0 for a cost nobody entered.
func (t *table) cost(r *sheetimport.Row, qty int64, back bool) *int64 {
	c, how := t.money(r, FieldCost)
	if how != good || c == 0 {
		n, how := t.number(r, FieldUnitCost)
		if how != good || qty == 0 {
			return nil
		}
		var ok bool
		if c, ok = times(n, qty, 3, t.opt.Exponent); !ok || c == 0 {
			return nil
		}
	}
	if c = abs(c); back {
		c = -c
	}
	return &c
}

// settleDates decides whether 03/04 is March or April, and returns the first
// and last day written above the headings. Both are zero when those rows
// don't say for certain which days the report covers.
func (t *table) settleDates() (from, to time.Time) {
	heading, certain := t.headingDates()
	monthFirst, dayFirst, example, dated := 0, 0, "", false
	see := func(d day, s string) {
		switch {
		case d.a > 12:
			dayFirst++
		case d.a > 0 && d.b > 12:
			monthFirst++
		case d.unsettled() && example == "":
			example = s
		}
	}
	if c, ok := t.col[FieldDate]; ok {
		for i := range t.body {
			s := at(&t.body[i], c)
			if d, ok := readDate(s, t.opt.Location); ok {
				see(d, s)
				dated = true
			}
		}
	}
	for _, h := range heading {
		if !dated || !h.day.unsettled() { // the rows' own dates are used first
			see(h.day, h.text)
		}
	}
	switch {
	case t.opt.DayFirst != nil:
		t.dayFirst = *t.opt.DayFirst
	case dayFirst > 0 && monthFirst > 0:
		t.note("The file writes some dates month first and some day first. A date that could be either was read month first.")
	case dayFirst > 0:
		t.dayFirst = true
	case monthFirst == 0 && example != "":
		t.example = short(example)
		if d, ok := readDate(example, nil); ok {
			if v, ok := d.at(false, time.UTC); ok {
				t.note("The dates could be month first or day first. They were read month first, so %s is %s.", short(example), v.Format("January 2, 2006"))
			}
		}
	}
	for _, h := range heading {
		if v, ok := h.day.at(t.dayFirst, t.place()); ok {
			from, to = widen(from, to, v)
		}
	}
	if !certain && !from.IsZero() && from.Equal(to) {
		if !dated {
			t.note("The file has the date %s above its columns, but doesn't say that this is the only day it covers.", from.Format("January 2, 2006"))
		}
		return time.Time{}, time.Time{}
	}
	return from, to
}

// settleBuckets looks for dates that stand for more than their own day, as in
// a report by month that dates each row the first. The expenses of the first
// to the last of those dates would be too few.
func (t *table) settleBuckets(lines []Line) {
	if !t.has(FieldDate) || t.has(FieldReceipt) {
		return
	}
	seen := map[time.Time]bool{}
	for _, l := range lines {
		if !l.Date.IsZero() {
			seen[l.Date] = true
		}
	}
	days := slices.SortedFunc(maps.Keys(seen), time.Time.Compare)
	every := func(ok func(time.Time) bool) bool {
		return !slices.ContainsFunc(days, func(d time.Time) bool { return !ok(d) })
	}
	heading := words(t.name(FieldDate))
	what, other := "", ""
	switch {
	case len(days) == 0:
		return
	case slices.Contains(heading, "week"):
		what = "week"
	case slices.Contains(heading, "month"):
		what = "month"
	case len(days) > 1 && (every(func(d time.Time) bool { return d.Day() == 1 }) || every(func(d time.Time) bool { return d.AddDate(0, 0, 1).Day() == 1 })):
		what = "month"
		if t.example != "" {
			other = fmt.Sprintf(" If %s has the day first, choose that under \"If the file was read wrong\" and read the file again.", t.example)
		}
	case len(days) > 2 && every(func(d time.Time) bool {
		return int(d.Sub(days[0]).Round(24*time.Hour).Hours())%(7*24) == 0
	}):
		what = "week"
	default:
		return
	}
	t.doubt("Each date may stand for a whole %s. Then the report covers more days than it seems to, and has more expenses.%s", what, other)
}

func (t *table) place() *time.Location {
	if t.opt.Location == nil {
		return time.UTC
	}
	return t.opt.Location
}

func widen(from, to, v time.Time) (time.Time, time.Time) {
	if from.IsZero() || v.Before(from) {
		from = v
	}
	if to.IsZero() || v.After(to) {
		to = v
	}
	return from, to
}

type written struct {
	day  day
	text string
	open bool // one end of a period: "Week ending"
}

// headingDates finds the report's dates in the rows above the headings:
// two on one row, or else those after From, To and the like, or else one on
// its own. When the report was printed is not one of them. certain is false
// when the only date may be one end of a period, or the day of printing.
func (t *table) headingDates() (dates []written, certain bool) {
	top := t.headTop
	if t.head < 0 {
		return nil, false
	}
	var ranges, labelled, plain []written
	for i := range t.all[:top] {
		label := byte(0) // 'r' for range, 'p' for printed, 'd' for report date
		var row, named []written
		last, open := "", false
		for j, c := range t.all[i].Cells {
			if len(c) > 300 {
				continue
			}
			if d, ok := serial(c); ok {
				if stored(&t.all[i], j) && label == 'r' {
					named = append(named, written{d, c, open})
				}
				continue
			}
			for k := 0; k < len(c); {
				if !digit(c[k]) && !letter(c[k]) {
					k++
					continue
				}
				if d, n, ok := dateAt(c[k:]); ok {
					w := written{d, c[k : k+n], open}
					if rest := strings.TrimLeft(c[k+n:], " ,T"); len(rest) > 2 && digit(rest[0]) && (rest[1] == ':' || rest[2] == ':') {
						w.day.clock = true
					}
					switch label {
					case 'r':
						named = append(named, w)
					case 'd':
						w.day.clock = false
						row = append(row, w)
					case 0:
						row = append(row, w)
					}
					k += n
					continue
				}
				end := k + 1
				if digit(c[k]) {
					for end < len(c) && digit(c[end]) {
						end++
					}
				} else {
					for end < len(c) && letter(c[end]) {
						end++
					}
					word := strings.ToLower(c[k:end])
					switch word {
					case "from", "to", "through", "thru", "between", "period", "range", "start", "end", "starting", "ending", "since", "dates", "week", "month", "year":
						open = true
					}
					switch word {
					case "date":
						if last == "report" && label != 'p' {
							label = 'd' // the day it covers, or was made
						} else if label != 'p' {
							label = 'r'
						}
					case "from", "to", "through", "thru", "between", "period", "range", "for", "start", "end", "starting", "ending", "since", "dates", "business", "day", "daily", "week":
						if label != 'p' || word == "from" {
							label = 'r'
						}
					case "printed", "print", "run", "generated", "created", "exported", "produced", "downloaded":
						label = 'p'
					}
					last = word
				}
				k = end
			}
		}
		if len(named) >= 2 {
			ranges = append(ranges, named...)
		} else if len(row) >= 2 {
			ranges = append(ranges, row...)
		} else {
			labelled, plain = append(labelled, named...), append(plain, row...)
		}
	}
	if len(ranges) > 0 {
		return ranges, true
	}
	if len(labelled) > 0 {
		return labelled, !slices.ContainsFunc(labelled, func(w written) bool { return w.open })
	}
	return slices.DeleteFunc(plain, func(w written) bool { return w.day.clock }), false
}
