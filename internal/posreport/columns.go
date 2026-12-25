package posreport

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// canon gives the word used below for each spelling found in headings.
// Plurals that count something (transactions, customers) are left alone:
// a number of receipts is not a receipt.
var canon = map[string]string{}

// known holds every word a heading is expected to use. A heading made of
// other words is trusted less.
var known = map[string]bool{}

func init() {
	for _, line := range strings.Split(strings.TrimSpace(`
qty quantity quantities qnty quan quant
units
unit
sales sale sls revenue revenues
sold
amount amt amnt amounts value
dollar dollars
ext extended extd extension
price prices prc retail
cost costs
cogs
desc descr description descriptions dscr
item product article prod itm
items products
dept department departments dpt
category categories cat class subcategory group family
number no num nbr nr
id
code codes
upc ean gtin barcode barcodes isbn
plu
sku skus
scan
lookup
name title
receipt rcpt ticket tkt invoice bill check chk order
orders receipts tickets invoices checks bills
trans transaction trx txn tran
transactions
discount disc discounts dscnt markdown markdowns coupon coupons promo promotion promotions
tax taxes vat gst hst pst taxe
total ttl tot totals
sub
subtotal subtot
gross grs
net nett
percent pct perc
avg average mean
date datetime timestamp
day
time hour
type kind
status state
void voided voids cancelled canceled
refund refunded refunds return returns returned
margin profit markup gp gm earnings
last previous prior ly lw first
hand onhand qoh oh stock inventory reorder instock
min max minimum maximum par
budget goal target forecast plan expected
variance var change diff difference rank growth
ytd mtd wtd qtd
tender tenders tendered payment payments pay paid cash credit debit visa mastercard amex ebt snap
non
tip tips gratuity commission
rate taxable exempt nontaxable
due balance points rounding shipping freight fee fees surcharge deposit
received ordered
msrp list suggested map
regular reg
expiration expiry exp start end
vendor supplier manufacturer mfr brand size uom measure pack color colour
store location register terminal station device till lane drawer shift branch site
customer customers cust client clients cardholder buyer patron guest guests member loyalty contact recipient
cashier clerk employee emp server waiter operator staff associate salesperson rep user driver attendant manager
phone telephone tel mobile cell fax email mail address street city zip postal postcode
card cards cc pan account acct license licence dob birth birthday ssn surname signature billing auth approval
count weight volume gallons gal gals liters litres lbs pounds
item's
each ea per
excl excluding ex exclusive before without less pre minus
incl including inc inclusive with plus after
of the in for at by and on this from to a is was w o line row record entry
menu selling actual current std standard business created closed posted opened completed
order's
scanned long short full sur
goods collected
reason note notes comment comments memo
county local
`), "\n") {
		words := strings.Fields(line)
		for _, w := range words {
			known[w] = true
		}
		// Lines whose words mean the same.
		switch words[0] {
		case "qty", "sales", "amount", "dollar", "ext", "price", "cost", "desc", "item", "items", "dept", "category", "number", "code", "upc", "sku", "name", "receipt", "trans",
			"discount", "tax", "total", "subtotal", "gross", "net", "percent", "avg", "date", "void", "refund", "excl", "incl", "gallons", "type", "each":
			for _, w := range words {
				canon[w] = words[0]
			}
		}
	}
	canon["amts"] = "amount"
}

var (
	privateWords = set(`customer customers cust client clients cardholder buyer patron guest guests member loyalty contact recipient
		cashier clerk employee emp server waiter operator staff associate salesperson rep user driver attendant manager
		phone telephone tel mobile cell fax email mail address street city zip postal postcode
		card cards cc pan account acct license licence dob birth birthday ssn surname signature billing auth approval`)
	contactWords = set(`phone telephone tel mobile cell email mail address street city billing`)
	// notSales are words that make a heading something else than what was
	// sold, whatever other words it has: "Last Cost", "Net Profit".
	notSales = set(`margin profit markup gp gm earnings percent last previous prior ly lw first
		hand onhand qoh oh stock inventory reorder instock min max minimum maximum par
		budget goal target forecast plan expected variance var change diff difference rank growth ytd mtd wtd qtd
		tender tenders tendered payment payments pay paid cash credit debit visa mastercard amex ebt snap non
		tip tips gratuity commission rate taxable exempt nontaxable due balance points rounding shipping freight fee fees surcharge deposit
		received ordered msrp list suggested map expiration expiry exp start end
		orders receipts tickets invoices checks bills transactions
		vendor supplier manufacturer mfr brand size uom measure pack color colour
		store location register terminal station device till lane drawer shift branch site reason note notes comment comments memo status state`)
	moneyWords = []string{"amount", "price", "cost", "cogs", "net", "gross", "total", "subtotal", "tax", "discount", "ext", "dollar"}
)

// words splits a heading into the words above: "NetSales", "NET_SALES" and
// "netsales" all give net, sales.
func words(h string) []string {
	if len(h) > 200 {
		h = h[:200]
	}
	var out []string
	var b strings.Builder
	flush := func() {
		if w := b.String(); w != "" && !all(w) {
			switch {
			case known[w]:
				out = append(out, w)
			default:
				if parts := split(w); parts != nil {
					out = append(out, parts...)
				} else {
					out = append(out, w)
				}
			}
		} else if w == "4" && slices.Contains(out, "last") {
			out = append(out, "card") // Last 4
		}
		b.Reset()
	}
	lower, letters := false, 0 // letters since the last full stop
	for _, r := range h {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if lower && unicode.IsUpper(r) {
				flush()
			}
			lower = unicode.IsLower(r)
			b.WriteRune(unicode.ToLower(r))
			letters++
			continue
		case r == '\'' || r == '’' || r == '.' && letters == 1: // U.P.C.
			letters = 0
			continue
		}
		flush()
		lower, letters = false, 0
		switch {
		case r == '&':
			out = append(out, "and")
		case r == '#':
			out = append(out, "number")
		case r == '%':
			out = append(out, "percent")
		case unicode.Is(unicode.Sc, r):
			out = append(out, "dollar")
		}
	}
	flush()
	for i, w := range out {
		if c := canon[w]; c != "" {
			out[i] = c
		}
	}
	for i := 0; i+1 < len(out); i++ {
		switch {
		case out[i] == "sub" && out[i+1] == "total":
			out = slices.Replace(out, i, i+2, "subtotal")
		case out[i] == "bar" && out[i+1] == "code":
			out = slices.Replace(out, i, i+2, "upc")
		}
	}
	return out
}

// split takes a run-together heading apart, such as extprice, into the
// fewest words; nil when it isn't made of known words.
func split(w string) []string {
	if len(w) < 5 || len(w) > 40 {
		return nil
	}
	type step struct{ from, words int }
	best := make([]step, len(w)+1)
	for end := 2; end <= len(w); end++ {
		for from := max(0, end-14); from <= end-2; from++ {
			if (from == 0 || best[from].words > 0) && known[w[from:end]] {
				if n := best[from].words + 1; best[end].words == 0 || n < best[end].words {
					best[end] = step{from, n}
				}
			}
		}
	}
	if best[len(w)].words == 0 {
		return nil
	}
	var out []string
	for end := len(w); end > 0; end = best[end].from {
		out = append(out, w[best[end].from:end])
	}
	slices.Reverse(out)
	return out
}

type candidate struct {
	field Field
	score int
}

// heading is what the words of one column heading say about it.
type heading struct {
	may      []candidate
	private  bool // people's names, cards and contact details: never read
	contact  bool // private, and a way to reach someone
	familiar bool // a heading registers use, though not one read here
	returns  bool // an amount or quantity given back
	units    bool // with returns: it counts units, not money
	stock    bool // what is on the shelf
	store    bool // which shop a row is from
	part     bool // sales of one kind, as in "Fuel Sales"
	rate     bool // a discount as a percentage
	profit   bool
	receipt  bool   // a figure for the whole receipt, not for one line
	bare     bool   // "Cost" or "Name" alone, which can mean two things
	flag     string // "void" or "refund" for a column of yes and no
}

func classify(h string) heading {
	w := words(h)
	if len(w) == 0 || len(w) > 8 {
		return heading{}
	}
	has := func(any ...string) bool {
		return slices.ContainsFunc(any, func(a string) bool { return slices.Contains(w, a) })
	}
	hasOf := func(m map[string]bool) bool {
		return slices.ContainsFunc(w, func(a string) bool { return m[a] })
	}
	only := func(allowed ...string) bool {
		return !slices.ContainsFunc(w, func(a string) bool { return !slices.Contains(allowed, a) })
	}
	unknown := 0
	for _, a := range w {
		if !known[a] {
			unknown++
		}
	}
	var out heading
	out.familiar = unknown == 0
	may := func(f Field, score int) {
		if score -= 15 * unknown; score > 0 && unknown < 3 {
			out.may = append(out.may, candidate{f, score})
		}
	}

	if has("tax") && only("tax", "state", "city", "county", "local", "sales", "amount", "total", "dollar") && has("state", "city", "county", "local") {
		may(FieldTax, 80)
		return out
	}
	if hasOf(privateWords) || has("first", "last", "full", "sur") && has("name") ||
		has("by") && has("sold", "sales", "created", "closed", "entered", "opened") || has("sold") && has("to") {
		out.private, out.contact = true, hasOf(contactWords)
		return out
	}
	if has("stock", "inventory") && has("number", "code", "id") && !has("dept", "category", "vendor", "supplier") {
		may(FieldCode, 75)
		return out
	}
	switch {
	case has("type"):
		switch {
		case has("item", "items"):
			may(FieldCategory, 40)
		case only("type"):
			may(FieldType, 70)
		case only("type", "trans", "sales", "receipt", "line", "row", "record", "entry", "of"):
			may(FieldType, 100)
		}
		return out
	case has("status") && only("status", "trans", "sales", "receipt", "line", "item"):
		may(FieldType, 60)
		out.flag = "status"
		return out
	case has("void") && only("void", "is", "was", "a", "item", "line", "trans"):
		may(FieldType, 50)
		out.flag = "void"
		return out
	case has("refund"):
		out.returns, out.units = !has("percent", "avg", "date", "reason", "number", "id", "tax"), has("qty", "units", "items", "count", "sold")
		if only("refund", "is", "was", "a", "item", "line", "trans") {
			may(FieldType, 45)
			out.flag = "refund"
		}
		return out
	case has("void"):
		return out
	}

	perUnit := has("each") || has("per") && has("unit", "item")
	withTax := has("tax") && has("incl", "with", "plus", "after", "and")
	noTax := has("tax") && has("excl", "before", "without", "less", "pre", "minus")
	noTax = noTax || has("tax") && has("w") && has("o")
	if hasOf(notSales) || has("per") && !perUnit {
		out.rate = has("discount") && has("percent")
		out.profit = has("profit", "gp", "earnings", "margin") && !has("percent")
		out.stock = has("onhand", "qoh", "oh", "stock", "inventory", "instock") || has("on") && has("hand")
		out.store = has("store", "location", "branch", "site") && only("store", "location", "branch", "site", "name", "number", "id", "code")
		return out
	}
	whole := has("receipt", "trans") // the whole receipt, when a line has products
	money := has(moneyWords...)

	switch {
	case has("gallons", "volume", "weight") && !has("sales", "amount", "price", "cost", "cogs", "tax", "discount", "dollar", "ext"):
		if !has("avg", "per") { // "Total Gallons" and "Net Weight" are no money
			may(FieldQty, 40)
		}
	case has("net") && has("sold") && only("net", "sold"):
		may(FieldQty, 70)
	case has("date"):
		score := 90
		if only("date", "sales", "trans", "receipt", "business", "time") {
			score = 100
		}
		may(FieldDate, score)
	case has("at", "on") && has("created", "closed", "sold", "completed", "posted"):
		may(FieldDate, 60)
	case has("day") && !money && !has("qty", "sales", "sold", "units"):
		may(FieldDate, 70)
	case has("cost", "cogs"):
		switch {
		case has("name", "code", "type", "qty", "units"):
		case has("cogs", "ext", "total", "goods", "line") || has("sales", "sold") && !has("item", "unit"):
			may(FieldCost, 100)
		case perUnit || has("unit", "item"):
			may(FieldUnitCost, 100)
		case has("avg", "current", "std", "standard"):
			may(FieldUnitCost, 60)
		default:
			out.bare = true
			may(FieldCost, 60)
			may(FieldUnitCost, 55)
		}
	case withTax && !has("discount"):
		out.receipt = whole
		may(FieldTotal, 100)
	case noTax && !has("gross"):
		out.receipt = whole
		may(FieldNet, 92)
	case has("discount") && has("excl", "before", "without"):
		may(FieldGross, 92)
	case has("discount") && has("after", "less", "minus"):
		may(FieldNet, 92)
	case has("tax") && !noTax:
		if has("code", "id", "type", "name", "category", "number") && !has("amount") || has("qty", "count", "avg") {
			break
		}
		out.receipt = whole
		score := 85
		if only("tax", "sales", "amount", "total", "collected", "dollar", "item", "line") {
			score = 95
		}
		may(FieldTax, score)
	case has("discount"):
		if has("name", "code", "id", "desc", "qty", "count", "number", "units", "avg", "category") {
			break
		}
		out.receipt = whole
		may(FieldDiscount, 100)
	case has("gross"):
		if has("qty", "units", "count", "weight") {
			may(FieldQty, 60)
			break
		}
		may(FieldGross, 100)
	case has("price"):
		switch {
		case has("sales", "amount") && strings.Contains(strings.ToLower(h), "retail"): // sales at retail, not one price
			may(FieldNet, 75)
		case has("qty", "code", "level", "number", "name"):
		case has("ext", "total"), has("line") && !has("item"): // a "line item" is one product
			may(FieldNet, 80)
		case has("regular"):
			may(FieldPrice, 30)
		case has("avg"):
			may(FieldPrice, 50)
		case perUnit || has("unit"):
			may(FieldPrice, 100)
		case has("net"):
			may(FieldPrice, 60)
		default:
			may(FieldPrice, 80)
		}
	case has("qty", "units"):
		if has("trans", "receipt", "avg") {
			break
		}
		score := 90
		if has("sold", "sales") || !has("units") {
			score = 100
		}
		if has("net") {
			score = 110 // what came back is off already
		}
		may(FieldQty, score)
	case has("sold") && !money:
		switch {
		case has("item", "items", "number"):
			may(FieldQty, 90)
		case only("sold"):
			may(FieldQty, 70)
		}
	case has("count"):
		if !has("trans", "receipt", "day", "avg") && !money {
			may(FieldQty, 50)
		}
	case has("items") && has("total") && !has("sales", "amount", "price"):
		may(FieldQty, 50)
	case has("receipt", "trans") && !money && !has("sales", "desc", "name", "time", "item", "items", "line", "avg"),
		has("sales") && has("number", "id") && !money && !has("item", "of"):
		// "Check" alone is a way to pay.
		if has("number", "id") {
			may(FieldReceipt, 100)
		} else if unknown == 0 && !strings.EqualFold(strings.TrimSpace(h), "check") {
			may(FieldReceipt, 80)
		}
	case has("dept", "category"):
		if money || has("sales") {
			break
		}
		if has("number", "id", "code") && !has("name", "desc") {
			may(FieldCategory, 40)
		} else if has("dept") {
			may(FieldCategory, 88)
		} else {
			may(FieldCategory, 90)
		}
	case has("desc", "name") && has("item", "menu", "upc", "plu", "sku"):
		may(FieldName, 100)
	case has("upc"):
		may(FieldCode, 100)
	case has("scan") && has("code"):
		may(FieldCode, 95)
	case has("plu"):
		may(FieldCode, 90)
	case has("sku"), has("lookup") && has("code"):
		may(FieldCode, 85)
	case has("item") && has("number", "id", "code"):
		may(FieldCode, 80)
	case has("code") && !money:
		may(FieldCode, 60)
	case has("line") && has("number", "id"):
	case money || has("sales"):
		out.receipt, out.part = whole, unknown > 0 && has("sales", "amount")
		switch {
		case has("name", "desc", "number", "id", "time", "avg", "period"):
		case has("subtotal"):
			may(FieldNet, 75)
		case has("net"):
			score := 90
			if has("sales", "amount") {
				score = 100
			}
			may(FieldNet, score)
		case has("ext"), has("line", "item", "items"):
			may(FieldNet, 80)
		case has("total") && has("collected"), has("total") && has("grand"):
			may(FieldTotal, 85)
		case has("total") && has("sales"):
			may(FieldNet, 70)
			may(FieldTotal, 65)
		case has("total"):
			may(FieldTotal, 70)
			may(FieldNet, 30)
		case has("sales") && has("amount", "dollar"), has("sold"):
			may(FieldNet, 75)
		case has("sales"):
			may(FieldNet, 65)
		case has("amount"):
			may(FieldNet, 60)
			may(FieldTotal, 35)
		}
	case has("desc"):
		may(FieldName, 85)
	case has("item"):
		may(FieldName, 80)
		may(FieldCode, 45)
	case has("items"):
		may(FieldName, 50)
		may(FieldQty, 40)
	case has("name"):
		out.bare = true
		may(FieldName, 60)
	case only("number"), only("id"):
		may(FieldCode, 30)
	}
	return out
}

// headingRow reads a row as column headings. score says how much it looks
// like those of a sales report: two for every different field, one for any
// other usual heading. It is 0 for a title and for a row with numbers.
func headingRow(cells []string) (info []heading, score int) {
	filled, numbers := 0, 0
	for _, c := range cells {
		if c == "" {
			continue
		}
		filled++
		if _, r := readNumber(c, false, false); r == good {
			numbers++
		} else if _, ok := readDate(c, nil); ok {
			numbers++
		}
	}
	if filled < 2 || numbers*4 > filled {
		return nil, 0
	}
	info = make([]heading, len(cells))
	seen := map[Field]bool{}
	for i, c := range cells {
		if c == "" {
			continue
		}
		info[i] = classify(c)
		for _, m := range info[i].may {
			if m.score >= 30 && !seen[m.field] {
				seen[m.field] = true
				score += 2
				break
			}
		}
		if info[i].private || info[i].familiar && len(info[i].may) == 0 {
			score++
		}
	}
	if len(seen) == 0 {
		return info, 0
	}
	return info, score
}

func classifyRow(cells []string) []heading {
	info := make([]heading, len(cells))
	for i, c := range cells {
		info[i] = classify(c)
	}
	return info
}

// short is a heading as shown to the owner.
func short(h string) string {
	h = oneLine(h)
	if utf8.RuneCountInString(h) > 80 {
		h = string([]rune(h)[:80])
	}
	return h
}
