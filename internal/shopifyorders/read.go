// Package shopifyorders reads the order and draft order files Shopify
// exports (one row per product line), and matches them with a business's
// own customers and products (#1756). It only reads: it saves nothing and
// changes no amount it was given.
package shopifyorders

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits on one file.
const (
	MaxOrders = 500
	MaxLines  = 5000
	// MaxOrderLines is more than Shopify allows in one order, and as many as
	// one page can edit.
	MaxOrderLines = 1000
	MaxQuantity   = 100000
	MaxCents      = 1_000_000_000 // 10,000,000.00: a line or total above it is a misread
	maxText       = 300
	maxNotes      = 2000
)

// Row is one row of the file: its line number and its cells.
type Row struct {
	Line  int
	Cells []string
}

// Draft order statuses, as Shopify names them.
const (
	StatusOpen        = "open"
	StatusInvoiceSent = "invoice_sent"
	StatusCompleted   = "completed"
)

// Line is one product line. Amounts are in cents.
type Line struct {
	Name, SKU, Barcode string
	Quantity           int
	Unit               int64 // price of one
	Discount           int64 // money off the whole line
	NotTaxable         bool  // Shopify charged no tax on it
}

// Total is the line's price after its own discount.
func (l Line) Total() int64 { return l.Unit*int64(l.Quantity) - l.Discount }

// Order is one order as the file has it.
type Order struct {
	Line        int    // where it starts in the file
	Number      string // "#D10"
	Status      string // StatusOpen, StatusInvoiceSent, StatusCompleted, or "" when the file doesn't say
	InvoiceSent string // when the invoice was sent, as written
	Created     string // when it was made, as written
	Date        time.Time
	Payment     string // "paid", "pending": past orders only
	Fulfillment string
	Name        string
	Company     string
	Email       string
	Phone       string
	Street      string
	City        string
	State       string
	Zip         string
	Currency    string
	Notes       string
	Lines       []Line

	// The file's own amounts; nil when it has none.
	Subtotal, Discount, Shipping, Tax, Total *int64

	// Problems stop the order from being imported.
	Problems []string
}

// Units is how many items the order has in all.
func (o Order) Units() int {
	n := 0
	for _, l := range o.Lines {
		n += l.Quantity
	}
	return n
}

// File is everything read from one file.
type File struct {
	Orders []Order
	// Ignored are columns that hold something and are not used.
	Ignored []string
}

// ErrNotOrders means the file has no columns of an order export.
var ErrNotOrders = errors.New("not an order export")

// Error is a problem with the whole file, in words for the owner.
type Error string

func (e Error) Error() string { return string(e) }

// columns are the names of each value, best first: a value is taken from the
// first of its columns that has one. The first name is the one Write uses.
// They cover Shopify's own export and the common export apps, compared after
// key().
var columns = []struct {
	field string
	names []string
}{
	{"number", []string{"name", "draft order", "draft order name", "order name", "order number", "draft", "order", "number"}},
	{"email", []string{"email", "customer email", "contact email"}},
	{"payment", []string{"financial status", "payment status", "payment status display"}},
	{"fulfillment", []string{"fulfillment status"}},
	{"currency", []string{"currency", "currency code"}},
	{"subtotal", []string{"subtotal", "price subtotal", "subtotal price"}},
	{"shipping", []string{"shipping", "price total shipping", "price shipping", "total shipping price", "shipping price"}},
	{"tax", []string{"taxes", "tax total", "total tax", "price total tax", "taxes total", "tax"}},
	{"total", []string{"total", "price total", "total price"}},
	{"discount", []string{"discount amount", "price total discount", "price total discounts", "price discount", "total discounts", "total discount", "discount"}},
	{"created", []string{"created at", "date created", "order date", "date", "created"}},
	{"quantity", []string{"lineitem quantity", "line item quantity", "line quantity", "item quantity", "quantity", "qty"}},
	{"title", []string{"lineitem name", "line item name", "line name", "item name", "line title", "lineitem title", "product", "product name", "item"}},
	{"variant", []string{"line variant title", "lineitem variant title"}},
	{"price", []string{"lineitem price", "line item price", "line price", "item price", "unit price"}},
	{"sku", []string{"lineitem sku", "line item sku", "line sku", "item sku", "sku"}},
	{"barcode", []string{"lineitem barcode", "line item barcode", "line variant barcode", "line barcode", "barcode"}},
	{"taxable", []string{"lineitem taxable", "line item taxable", "line taxable"}},
	{"linediscount", []string{"lineitem discount", "line item discount", "line discount", "item discount"}},
	{"linetype", []string{"line type", "lineitem type"}},
	{"company", []string{"billing company", "company", "customer company", "company name", "business", "business name", "shipping company"}},
	{"customer", []string{"billing name", "customer", "customer name", "client", "shipping name"}},
	{"first", []string{"customer first name", "billing first name"}},
	{"last", []string{"customer last name", "billing last name"}},
	{"phone", []string{"phone", "customer phone", "billing phone", "shipping phone"}},
	{"street", []string{"billing address1", "billing address 1", "billing street", "shipping address1", "shipping street"}},
	{"city", []string{"billing city", "shipping city"}},
	{"state", []string{"billing province name", "billing province", "billing province code", "shipping province"}},
	{"zip", []string{"billing zip", "shipping zip"}},
	{"notes", []string{"notes", "note"}},
	{"status", []string{"draft status", "status", "draft order status"}},
	{"invoicesent", []string{"invoice sent at", "invoice sent"}},
}

// quiet are Shopify columns that say nothing the owner would miss, or repeat
// what another one says, so they are not listed as unused.
var quiet = regexp.MustCompile(`^(id|legacy.*|command|accepts marketing|lineitem (compare at price|requires shipping|fulfillment status)|billing .*|shipping .*|payment .*|risk level|source|vendor|device id|receipt number|duties|employee|location|invoice url|tags command|row .*|top row|tax \d+ (name|value)|updated at|line (id|command|product id|variant id|product handle|vendor|total|weight|grams|gram|requires shipping|gift card|fulfillment service|properties|force gift card|customer id)|customer (id|tags|note|state|accepts marketing|orders count|total spent)|weight total|tax included|taxes included)$`)

var separators = regexp.MustCompile(`[^\p{L}\p{N}]+`)

// key makes column names and people's and products' names comparable: lower
// case, with every run of punctuation and spaces as one space.
func key(s string) string {
	return strings.TrimSpace(separators.ReplaceAllString(strings.ToLower(s), " "))
}

type header map[string][]int // field -> its columns, best first

func readHeader(cells []string) (h header, unused map[int]string) {
	at := map[string][]int{}
	for i, c := range cells {
		if k := key(c); k != "" {
			at[k] = append(at[k], i)
		}
	}
	h, unused = header{}, map[int]string{}
	used := map[int]bool{}
	for _, c := range columns {
		for _, n := range c.names {
			for _, i := range at[n] {
				if !used[i] {
					h[c.field] = append(h[c.field], i)
					used[i] = true
				}
			}
		}
	}
	for i, c := range cells {
		if !used[i] && key(c) != "" && !quiet.MatchString(key(c)) {
			unused[i] = strings.TrimSpace(c)
		}
	}
	return h, unused
}

// notedPrice is an amount written into a line's notes, the way a draft copied
// into the New orders list keeps what that list has no column for:
// "original unit price USD 4.55; original line total USD 18.20".
var notedPrice = regexp.MustCompile(`(?i)\boriginal (unit price|line total|order total)[: ]+(?:([A-Z]{3}) )?\$?([0-9][0-9,]*(?:\.[0-9]+)?)[ ;.]*`)

// noted takes the amounts out of a line's notes.
func noted(notes string) (rest, unit, line, total, currency string) {
	for _, m := range notedPrice.FindAllStringSubmatch(notes, -1) {
		switch strings.ToLower(m[1]) {
		case "unit price":
			unit, currency = m[3], m[2]
		case "line total":
			line = m[3]
		default:
			total = m[3]
		}
	}
	if unit == "" {
		return notes, "", "", "", ""
	}
	return strings.Trim(notedPrice.ReplaceAllString(notes, ""), " ;"), unit, line, total, currency
}

// HasNotedPrices reports whether a list carries its prices in its notes.
func HasNotedPrices(s string) bool {
	_, unit, _, _, _ := noted(s)
	return unit != ""
}

// IsOrderFile reports whether a row names the columns of an order export
// with a row for each product line.
func IsOrderFile(cells []string) bool {
	h, _ := readHeader(cells)
	for _, need := range []string{"number", "quantity", "price"} {
		if len(h[need]) == 0 {
			return false
		}
	}
	return len(h["title"]) > 0 || len(h["sku"]) > 0
}

// Read reads the rows of a file. loc and country say how to read a date
// without a time zone, or one such as 3/4/2026.
func Read(rows []Row, loc *time.Location, country string) (File, error) {
	head := -1
	for i := range min(len(rows), 5) {
		inNotes := false
		if h, _ := readHeader(rows[i].Cells); len(h["number"]) > 0 && len(h["quantity"]) > 0 && len(h["title"]) > 0 && len(h["price"]) == 0 && len(h["notes"]) > 0 && i+1 < len(rows) {
			inNotes = slices.ContainsFunc(rows[i+1:], func(r Row) bool { return HasNotedPrices(strings.Join(r.Cells, "\n")) })
		}
		if inNotes || IsOrderFile(rows[i].Cells) {
			head = i
			break
		}
	}
	if head < 0 {
		return File{}, ErrNotOrders
	}
	h, unused := readHeader(rows[head].Cells)
	var f File
	var groups []*group
	byNumber := map[string]*group{}
	lines := 0
	for _, r := range rows[head+1:] {
		cell := func(i int) string {
			if i < len(r.Cells) {
				return strings.TrimSpace(r.Cells[i])
			}
			return ""
		}
		get := func(field string) string {
			for _, i := range h[field] {
				if v := cell(i); v != "" {
					return v
				}
			}
			return ""
		}
		for i, name := range unused {
			if cell(i) != "" {
				f.Ignored = append(f.Ignored, name)
				delete(unused, i)
			}
		}
		notes, notedUnit, notedLine, notedTotal, notedCurrency := get("notes"), "", "", "", ""
		if len(h["price"]) == 0 {
			notes, notedUnit, notedLine, notedTotal, notedCurrency = noted(notes)
		}
		number := get("number")
		var g *group
		switch {
		case number != "":
			if g = byNumber[NumberKey(number)]; g == nil {
				if len(groups) == MaxOrders {
					return File{}, Error(fmt.Sprintf("Import up to %d orders at a time. Export fewer orders from Shopify at once.", MaxOrders))
				}
				g = &group{o: Order{Line: r.Line, Number: clip(number, 60)}, first: map[string]string{}}
				groups, byNumber[NumberKey(number)] = append(groups, g), g
			}
		case len(groups) > 0 && (get("title") != "" || get("sku") != ""):
			// Some apps give the number on the order's first row only.
			g = groups[len(groups)-1]
		default:
			if strings.Join(r.Cells, "") != "" {
				return File{}, Error(fmt.Sprintf("Line %d has no order number, so it can't be told which order it belongs to. Export the file from Shopify again and choose it without changing it.", r.Line))
			}
			continue
		}
		for _, field := range orderFields {
			v := get(field)
			switch {
			case field == "notes":
				v = notes
			case field == "total" && v == "":
				v = notedTotal
			case field == "currency" && v == "":
				v = notedCurrency
			}
			if v == "" {
				continue
			}
			if have, ok := g.first[field]; !ok {
				g.first[field] = v
			} else if field == "notes" && have != v && !strings.Contains(have, v) {
				g.first[field] = have + "\n" + v // a note on a single line is kept too
			} else if have != v && slices.Contains(agreeing, field) {
				g.o.problem("Its rows give two different values for " + agreeingName[field] + ": " + clip(have, 40) + " and " + clip(v, 40) + ".")
			}
		}
		if t := key(get("linetype")); t != "" && t != "line item" && t != "lineitem" && t != "custom" && t != "product" {
			continue // a discount or shipping row: those amounts are in the totals
		}
		title, sku, qty, price := get("title"), get("sku"), get("quantity"), get("price")
		if len(h["price"]) == 0 {
			price = notedUnit
		}
		if title == "" && sku == "" && qty == "" && price == "" {
			continue
		}
		if lines++; lines > MaxLines {
			return File{}, Error(fmt.Sprintf("Import up to %d product lines at a time. Export fewer orders from Shopify at once.", MaxLines))
		}
		g.addLine(r.Line, title, get("variant"), sku, get("barcode"), qty, price, get("linediscount"), get("taxable"))
		if l := g.o.Lines[len(g.o.Lines)-1]; notedLine != "" {
			if c, ok := Money(notedLine); !ok || c != l.Total() {
				g.o.problem(fmt.Sprintf("Line %d: its quantity and price don't come to its line total of %s.", r.Line, clip(notedLine, 20)))
			}
		}
	}
	if len(groups) == 0 {
		return File{}, Error("The file has column names but no orders.")
	}
	slices.Sort(f.Ignored)
	for _, g := range groups {
		f.Orders = append(f.Orders, g.finish(loc, country))
	}
	return f, nil
}

// orderFields belong to the order, not a line.
var orderFields = []string{"email", "payment", "fulfillment", "currency", "subtotal", "shipping", "tax", "total", "discount", "created",
	"company", "customer", "first", "last", "phone", "street", "city", "state", "zip", "notes", "status", "invoicesent"}

// agreeing are the ones where a second, different value would mean two
// orders share a number.
var (
	agreeing     = []string{"total", "created", "email"}
	agreeingName = map[string]string{"total": "the total", "created": "the date", "email": "the email"}
)

type group struct {
	o     Order
	first map[string]string
}

func (o *Order) problem(p string) {
	if !slices.Contains(o.Problems, p) {
		o.Problems = append(o.Problems, p)
	}
}

func (g *group) addLine(at int, title, variant, sku, barcode, qty, price, discount, taxable string) {
	if variant != "" && !strings.EqualFold(variant, "Default Title") && !strings.Contains(key(title), key(variant)) {
		title += " - " + variant
	}
	l := Line{Name: clip(title, maxText), SKU: clip(strings.TrimPrefix(sku, "'"), 100), Barcode: clip(strings.TrimPrefix(barcode, "'"), 100)}
	if l.Name == "" {
		l.Name = l.SKU
	}
	bad := func(msg string) { g.o.problem(fmt.Sprintf("Line %d: %s", at, msg)) }
	if l.Name == "" {
		bad("the product has no name or SKU.")
	}
	n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSuffix(qty, ".00"), ".0"))
	if err != nil || n < 1 || n > MaxQuantity {
		bad(fmt.Sprintf("the quantity %q can't be used. It must be a whole number from 1 to %d.", clip(qty, 20), MaxQuantity))
		n = 0
	}
	l.Quantity = n
	c, ok := Money(price)
	if !ok {
		bad(fmt.Sprintf("the price %q can't be read.", clip(price, 20)))
	}
	l.Unit = c
	if discount != "" {
		if l.Discount, ok = Money(strings.TrimPrefix(discount, "-")); !ok {
			bad(fmt.Sprintf("the discount %q can't be read.", clip(discount, 20)))
		}
	}
	if l.Total() < 0 {
		bad("the discount is more than the line.")
	}
	if l.Unit*int64(l.Quantity) > MaxCents {
		bad("the amount is too large to be right.")
	}
	switch key(taxable) {
	case "false", "no", "0":
		l.NotTaxable = true
	}
	g.o.Lines = append(g.o.Lines, l)
}

func (g *group) finish(loc *time.Location, country string) Order {
	o, v := &g.o, g.first
	o.Name, o.Company = v["customer"], v["company"]
	if n := strings.TrimSpace(v["first"] + " " + v["last"]); n != "" {
		o.Name = n
	}
	o.Name, o.Company = clip(o.Name, maxText), clip(o.Company, maxText)
	o.Email = clip(strings.ToLower(v["email"]), maxText)
	o.Phone = clip(strings.TrimLeft(v["phone"], "'"), 40)
	o.Street, o.City, o.State, o.Zip = clip(v["street"], maxText), clip(v["city"], 100), clip(v["state"], 100), clip(strings.TrimPrefix(v["zip"], "'"), 20)
	o.Currency = strings.ToUpper(clip(v["currency"], 10))
	o.Notes = clip(v["notes"], maxNotes)
	o.Payment, o.Fulfillment = clip(strings.ToLower(v["payment"]), 40), clip(strings.ToLower(v["fulfillment"]), 40)
	o.Created = clip(v["created"], 60)
	o.Status = status(v["status"])
	if sent := v["invoicesent"]; sent != "" {
		switch key(sent) {
		case "false", "no", "0":
		default:
			o.InvoiceSent = clip(sent, 60)
			if o.Status == "" || o.Status == StatusOpen {
				o.Status = StatusInvoiceSent
			}
		}
	}
	for _, m := range []struct {
		field, name string
		to          **int64
	}{{"subtotal", "subtotal", &o.Subtotal}, {"discount", "discount", &o.Discount}, {"shipping", "shipping", &o.Shipping},
		{"tax", "tax", &o.Tax}, {"total", "total", &o.Total}} {
		s := v[m.field]
		if s == "" {
			continue
		}
		if m.field == "discount" {
			s = strings.TrimPrefix(s, "-") // some apps write money off as a negative
		}
		c, ok := Money(s)
		if !ok || c > MaxCents {
			o.problem(fmt.Sprintf("The %s %q can't be read.", m.name, clip(s, 20)))
			continue
		}
		*m.to = &c
	}
	if NumberKey(o.Number) == "" {
		o.problem("Its order number can't be read.")
	}
	if len(o.Lines) > MaxOrderLines {
		o.problem(fmt.Sprintf("It has more than %d product lines.", MaxOrderLines))
	}
	if len(o.Lines) == 0 {
		o.problem("It has no product lines.")
	}
	d, why := Date(o.Created, loc, country)
	if why != "" {
		o.problem(why)
	}
	o.Date = d
	return *o
}

func status(s string) string {
	switch key(s) {
	case "open", "draft":
		return StatusOpen
	case "invoice sent":
		return StatusInvoiceSent
	case "completed", "complete", "closed":
		return StatusCompleted
	}
	return ""
}

// NumberKey is what makes two order numbers the same: "#D10", "d10" and
// "# D10" are.
func NumberKey(s string) string {
	return strings.TrimPrefix(strings.ToLower(strings.Join(strings.Fields(s), "")), "#")
}

var amount = regexp.MustCompile(`^[0-9]{1,3}(,[0-9]{3})+(\.[0-9]+)?$|^[0-9]+(\.[0-9]*)?$|^\.[0-9]+$`)

// Money reads an amount such as 1,118.29 or $4.00 in cents. A fraction of a
// cent is refused, never rounded.
func Money(s string) (int64, bool) {
	s = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(s), "$'"))
	if !amount.MatchString(s) {
		return 0, false
	}
	whole, frac, _ := strings.Cut(strings.ReplaceAll(s, ",", ""), ".")
	frac = strings.TrimRight(frac, "0")
	if len(frac) > 2 || len(whole) > 10 {
		return 0, false
	}
	c, err := strconv.ParseInt("0"+whole+(frac + "00")[:2], 10, 64)
	return c, err == nil
}

var slashed = regexp.MustCompile(`^([0-9]{1,2})[/.-]([0-9]{1,2})[/.-]([0-9]{4})\b`)

// Date reads the day an order was made. A time with an offset, which is how
// Shopify writes it, is the day it was in the store. why is set when it
// can't be read.
func Date(s string, loc *time.Location, country string) (d time.Time, why string) {
	if s == "" {
		return d, "It has no date."
	}
	if loc == nil {
		loc = time.UTC
	}
	day := func(t time.Time) (time.Time, string) {
		if t.Year() < 2000 || t.Year() > 2100 {
			return time.Time{}, fmt.Sprintf("The date %q is not one that can be used.", s)
		}
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), ""
	}
	// +00:00 is a time in UTC, as an app writes it, not the store's own.
	utc := strings.HasSuffix(s, "Z") || strings.HasSuffix(s, "+0000") || strings.HasSuffix(s, "+00:00")
	for _, l := range []string{"2006-01-02 15:04:05 -0700", "2006-01-02 15:04:05 -07:00", "2006-01-02T15:04:05-07:00"} {
		if t, err := time.Parse(l, s); err == nil && !utc {
			return day(t)
		}
	}
	for _, l := range []string{time.RFC3339Nano, "2006-01-02 15:04:05 -0700", "2006-01-02 15:04:05 -07:00", "2006-01-02 15:04:05 UTC", "2006-01-02 15:04:05Z"} {
		if t, err := time.Parse(l, s); err == nil {
			return day(t.In(loc))
		}
	}
	for _, l := range []string{"2006-01-02", "2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04", "Jan 2, 2006", "January 2, 2006", "2 Jan 2006", "2 January 2006"} {
		if t, err := time.Parse(l, s); err == nil {
			return day(t)
		}
	}
	// 10/29/2026: how Excel shows it after the file was opened and saved.
	if m := slashed.FindStringSubmatch(s); m != nil {
		month, _ := strconv.Atoi(m[1])
		dom, _ := strconv.Atoi(m[2])
		year, _ := strconv.Atoi(m[3])
		if country != "" && country != "US" && month != dom && month <= 12 && dom <= 12 {
			return d, fmt.Sprintf("The date %q can be read two ways. Choose the file from Shopify without opening it in Excel first.", s)
		}
		if month > 12 {
			month, dom = dom, month
		}
		t := time.Date(year, time.Month(month), dom, 0, 0, 0, 0, time.UTC)
		if month >= 1 && month <= 12 && t.Day() == dom {
			return day(t)
		}
	}
	return d, fmt.Sprintf("The date %q can't be read.", s)
}

// clip shortens s to n characters.
func clip(s string, n int) string {
	s = strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), ""))
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
