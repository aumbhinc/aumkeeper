package services

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"aumkeeper/internal/sheetimport"
)

// Reading any product list (#627). An owner's file comes from their old
// register, supplier or spreadsheet, so its columns have any name and order.
// The columns are recognised from their headings, the owner can change the
// matches, and the result is an importTable like any other import's.

// ImportField is a product detail a column can be matched to.
type ImportField struct {
	Key, Label string
	More       bool // shown under "More details"
}

// ImportFields are the choices on the matching page, in order.
var ImportFields = []ImportField{
	{Key: "name", Label: "Product name"},
	{Key: "barcode", Label: "Barcode"},
	{Key: "sku", Label: "SKU or item number"},
	{Key: "price", Label: "Selling price"},
	{Key: "cost", Label: "Cost of one unit"},
	{Key: "stock", Label: "Stock on hand"},
	{Key: "category", Label: "Category"},
	{Key: "supplier", Label: "Supplier"},
	{Key: "brand", Label: "Brand", More: true},
	{Key: "description", Label: "Description", More: true},
	{Key: "unit", Label: "Unit, such as each or case", More: true},
	{Key: "family", Label: "Family", More: true},
	{Key: "variant", Label: "Variant", More: true},
	{Key: "manufacturer", Label: "Manufacturer", More: true},
	{Key: "part", Label: "Part number", More: true},
	{Key: "specifications", Label: "Specifications", More: true},
	{Key: "id", Label: "AumKeeper product ID", More: true},
	{Key: "madetoorder", Label: "Made to order, yes or no", More: true},
}

// importHeadings are the column headings recognised for each field, as
// NormalizeHeader writes them, the surest first. Case cost and case price
// are left out on purpose: AumKeeper keeps the cost and price of one unit.
var importHeadings = func() map[string]importHeading {
	out := map[string]importHeading{}
	for field, names := range map[string]string{
		"name":           "name|product name|product|item name|item|product title|title|item title|product description|item description|menu item|article|dish|dish name|menu item name",
		"barcode":        "barcode|bar code|barcodes|upc|upc code|upc number|upc ean|ean|ean code|ean13|gtin|scan code|scancode|plu upc|upc plu|upc barcode|barcode number|product barcode|item barcode|primary barcode|primary upc",
		"sku":            "sku|sku number|item number|item no|item code|item id|product code|product number|product id|stock code|plu|plu code|plu number|code|style number|internal id|custom sku",
		"price":          "price|selling price|retail price|sell price|regular price|unit price|retail|unit retail|price 1|reg price|current price|store price|default price|price each|list price|msrp|online price|sale price|current retail|suggested retail|suggested retail price|srp",
		"cost":           "cost|unit cost|cost price|purchase price|buy price|buying price|average cost|avg cost|average unit cost|last cost|cost per item|cost each|cost per unit|wholesale cost|default unit cost|supply price|item cost|default cost",
		"stock":          "stock|opening stock|quantity|qty|on hand|qty on hand|quantity on hand|in stock|current stock|stock on hand|stock quantity|stock qty|stock level|inventory|inventory quantity|qoh|oh|qty in stock|quantity in stock|units on hand|current quantity|available|count",
		"category":       "category|category name|product category|categories|department|department name|dept|dept name|product group|group|product type|class|type|menu group|section|menu section",
		"supplier":       "supplier|supplier name|vendor|vendor name|primary vendor|primary supplier|default vendor|distributor|preferred vendor",
		"brand":          "brand|brand name",
		"description":    "description|long description|details|notes",
		"unit":           "unit|unit of measure|uom|unit type|sold by",
		"family":         "family|product family",
		"variant":        "variant|variation|variation name|variant name",
		"manufacturer":   "manufacturer|mfr|maker",
		"part":           "part number|part no|mpn|manufacturer part number|mfr part number|manufacturer sku",
		"specifications": "specifications|specs|attributes",
		"id":             "id",
		"madetoorder":    "made to order|is made to order|made to order item|cooked to order|prepared to order",
	} {
		for rank, n := range strings.Split(names, "|") {
			out[n] = importHeading{field, rank}
		}
	}
	return out
}()

type importHeading struct {
	field string
	rank  int
}

// perCase marks a heading about a case or pack, not one unit.
var (
	perCase   = regexp.MustCompile(`(?i)\b(?:cases?|cs|cartons?|ctn|packs?|packages?|pkg|pk|sleeves?|trays?|crates?|bundles?|rolls?|bags?|dozen|dz|box|boxes|pallets?|per\s+\d+)\b`)
	bracketed = regexp.MustCompile(`[(\[][^)\]]*`)
	anyNumber = regexp.MustCompile(`\d+`)
)

// aboutMany reports whether a heading is about several units: it names a
// pack, or, for an amount, has a number other than 1 in brackets, as in "Cost (per
// 12)". A number of 1000 or more is a year or a code.
func aboutMany(h string, counts bool) bool {
	h = strings.ReplaceAll(h, "_", " ")
	if perCase.MatchString(h) || !counts {
		return perCase.MatchString(h)
	}
	for _, in := range bracketed.FindAllString(h, -1) {
		for _, n := range anyNumber.FindAllString(in, -1) {
			if n = strings.TrimLeft(n, "0"); n != "1" && len(n) < 4 {
				return true
			}
		}
	}
	return false
}

// headingOf is what a heading names, or "" when it isn't recognised. "In
// stock?" is a yes or no, not a count.
func headingOf(h string) importHeading {
	h = cutHeading(h)
	x := importHeadings[sheetimport.NormalizeHeader(h)]
	switch x.field {
	case "price", "cost", "stock", "barcode":
		if aboutMany(h, x.field == "price" || x.field == "cost") || x.field == "price" && strings.Contains(strings.ToLower(h), "wholesale") || strings.HasSuffix(strings.TrimSpace(h), "?") {
			return importHeading{}
		}
	case "id":
		// As AumKeeper's own export writes it. Other systems have an "ID" or
		// "Id" of their own, which says nothing about a product here.
		if strings.TrimSpace(h) != "id" {
			return importHeading{}
		}
	}
	return x
}

// cutHeading keeps the start of a heading. Nobody writes a longer one, and
// what a file calls its columns is looked at with every pattern there is.
func cutHeading(h string) string {
	h, _ = cutRunes(h, 200)
	return h
}

// ImportMapping is how an owner's file is read. The zero value recognises
// the columns.
type ImportMapping struct {
	// Custom: Columns was chosen by the owner, by column number from 0.
	Custom bool `json:"custom,omitempty"`
	// NoHeader: the first row is already a product.
	NoHeader bool           `json:"noHeader,omitempty"`
	Columns  map[string]int `json:"columns,omitempty"`
	// Update names the details to change on products that are already in the
	// catalog, from ImportUpdatable (#1414, #1714).
	Update map[string]bool `json:"update,omitempty"`
	// Only: rows that match no product are skipped, never added. nil until
	// the owner chooses: then it is on for a file with this catalog's IDs.
	Only *bool `json:"only,omitempty"`
	// Menu is the owner's answer to "Is this a food menu, made to order?"
	// for the whole file (#1432): nil until they answer, and then the rows
	// without a made-to-order cell of their own follow it.
	Menu *bool `json:"menu,omitempty"`
}

// ImportUpdatable are the details an import can change on a product that is
// already in the catalog.
var ImportUpdatable = []string{"name", "brand", "description", "category", "price", "cost", "stock", "madetoorder"}

// ImportUpdateOnly is the choice, beside those, to add no new products.
const ImportUpdateOnly = "only"

// ImportColumn is one column of the owner's file.
type ImportColumn struct {
	Index   int
	Name    string // its heading, or "Column C"
	Samples []string
}

// importReading is a file read with a mapping.
type importReading struct {
	table   importTable
	columns []ImportColumn
	mapping ImportMapping // with the recognised columns filled in
	// broken says why nothing in the file can be used, if so.
	broken string
}

// readImport turns a file's rows into an importTable. ok is false when no
// column gives the product's name, so the owner has to choose one.
func readImport(rows []sheetimport.Row, m ImportMapping) (out importReading, ok bool) {
	if len(rows) == 0 {
		return out, false
	}
	header := 0
	if m.NoHeader {
		header = -1
	} else {
		header = headerRow(rows)
	}
	body := rows[header+1:]
	var names []string
	if header >= 0 {
		for _, n := range rows[header].Cells {
			names = append(names, cutHeading(n))
		}
	}
	out.columns = importColumnsOf(names, body)
	if out.broken = brokenLines(rows, header); out.broken != "" {
		return out, false
	}

	if !m.Custom && header >= 0 {
		records := make([][]string, 1, len(body)+1)
		records[0] = names
		var figures []int
		for c, n := range names {
			if vendorFigure.MatchString(n) {
				figures = append(figures, c)
			}
		}
		for _, r := range body {
			rec := slices.Clone(r.Cells)
			for _, c := range figures {
				if c < len(rec) {
					rec[c] = exactNumber(r, c)
				}
			}
			records = append(records, rec)
		}
		if t, vendor := vendorTable(records); vendor {
			var amounts []int
			for c, n := range names {
				if vendorAmount.MatchString(n) {
					amounts = append(amounts, c)
				}
			}
			t.notes = append(t.notes, splitAmounts(amounts, body)...)
			hiddenNote(&t, body)
			sold := newSaleMarks(names, body)
			t.skipped = map[int]string{}
			coded := vendorCodes(names)
			for i, l := range t.lines {
				t.skipped[i] = sold.vendorReason(&t, i, rows[header+l-1])
				if t.skipped[i] == "" {
					t.skipped[i] = madeADate(rows[header+l-1], coded, nil)
				}
				t.lines[i] = rows[header+l-1].Line
			}
			t.update, t.only, t.menu = m.Update, m.Only, m.Menu
			t.notes = append(t.notes, sold.notes()...)
			t.tidyValues()
			out.table, out.mapping = t, m
			return out, true
		}
	}
	// What makes the price unsure stays unsure until the owner chooses it,
	// whatever else they change.
	guess := guessColumns(names, body)
	doubts, unsure := settleColumns(guess, names, body)
	if m.Custom {
		doubts = nil
	} else {
		m.Columns = guess
	}
	cols := map[string]int{}
	used := map[int]bool{}
	for _, f := range ImportFields {
		if c, chosen := m.Columns[f.Key]; chosen && c >= 0 && c < len(out.columns) {
			cols[f.Key] = c
			used[c] = true
		}
	}
	var options []int
	if c, named := cols["name"]; named {
		var alike string
		if options, alike = optionsOf(names, body, c); alike != "" && !m.Custom {
			doubts = append(doubts, alike)
		}
		_, own := cols["variant"]
		if _, family := cols["family"]; len(options) > 0 && !m.Custom && !own && !family {
			cols["variant"] = options[0]
		}
		if c, has := cols["variant"]; !has || len(options) == 0 || c != options[0] {
			options = nil
		}
		for _, c := range options {
			used[c] = true
		}
	}
	m.Columns = cols
	out.mapping = m
	if _, named := cols["name"]; !named && !priceList(cols) && (unsure == "" || !hasCode(cols)) {
		return out, false
	}
	if _, named := cols["name"]; named && !m.Custom && importHeadings[sheetimport.NormalizeHeader(out.columns[cols["name"]].Name)].field == "description" {
		doubts = append(doubts, "The product name is read from "+out.columns[cols["name"]].Name+". Choose another column below if that is wrong.")
	}
	t := importTable{update: m.Update, only: m.Only, menu: m.Menu, unsold: map[int]string{}, cols: map[string]int{"barcodes": len(ImportFields)}}
	for i, f := range ImportFields {
		t.cols[f.Key] = i
	}
	t.skipped = map[int]string{}
	priced := 0
	for _, r := range body {
		rec := make([]string, len(ImportFields)+1)
		for i, f := range ImportFields {
			if c, mapped := cols[f.Key]; mapped && c < len(r.Cells) {
				rec[i] = r.Cells[c]
				if f.Key == "price" || f.Key == "cost" || f.Key == "stock" {
					rec[i] = exactNumber(r, c)
				}
			}
		}
		if len(options) > 0 {
			rec[t.cols["variant"]] = optionText(r, options)
		}
		// A variant is one of something: of the product it names.
		if rec[t.cols["variant"]] != "" && rec[t.cols["family"]] == "" {
			rec[t.cols["family"]] = rec[t.cols["name"]]
		}
		if rec[t.cols["price"]] != "" {
			priced++
		}
		t.body = append(t.body, rec)
		t.lines = append(t.lines, r.Line)
	}
	at := func(f string) int {
		if c, mapped := cols[f]; mapped {
			return c
		}
		return -1
	}
	if _, priced := cols["price"]; priced {
		unsure = ""
	} else if unsure == "" && at("stock") < 0 && at("cost") < 0 {
		unsure = sizeColumns(names, body)
	}
	codes, texts := []int{at("sku"), at("variant")}, []int{at("name"), at("barcode")}
	codes = append(codes, options...)
	sold := newSaleMarks(names, body)
	kind := slices.IndexFunc(names, func(n string) bool { return sheetimport.NormalizeHeader(n) == "entity type" })
	// Registers print section names and totals between the products.
	for n, rec := range t.body {
		name := rec[t.cols["name"]]
		inactive, dated := sold.reason(body[n]), madeADate(body[n], codes, texts)
		switch {
		case kind >= 0 && kind < len(body[n].Cells) && strings.HasPrefix(strings.ToUpper(body[n].Cells[kind]), "MODIFIER"):
			t.skipped[n] = "This is a modifier, such as an extra or a choice, not a product."
		case inactive != "":
			t.skipped[n], t.unsold[n] = inactive, dated
		case unsure != "" && filledCells(body[n]) > 1:
			t.skipped[n], t.unsure = unsure, unsure
		case dated != "":
			t.skipped[n] = dated
		case rec[t.cols["sku"]] == "" && rec[t.cols["barcode"]] == "" && rec[t.cols["id"]] == "" && (isTotal(body[n].Cells) || len(name) <= 200 && totalRow.MatchString(name)):
			t.skipped[n] = "This looks like a total, not a product. If it is a product, give it a SKU or barcode."
		case (priced*2 >= len(t.body) || shortLine(body[n], header, rows)) && filledCells(body[n]) == 1:
			t.skipped[n] = "This row has only a name, like the title of a section. Give it a price if it is a product."
		}
	}
	if _, named := cols["name"]; !named {
		t.nameless = true
		t.notes = append(t.notes, "No column has the product's name, so this list can only update products you already have.")
	}
	if at("id") < 0 { // AumKeeper's own archived products are updated too
		t.notes = append(t.notes, sold.notes()...)
	}
	if kind >= 0 && !t.nameless {
		t.preferPriced()
	}
	var amounts []int
	for _, f := range []string{"price", "cost"} {
		if c, mapped := cols[f]; mapped {
			amounts = append(amounts, c)
		}
	}
	t.notes = append(t.notes, splitAmounts(amounts, body)...)
	t.notes = append(t.notes, doubts...)
	hiddenNote(&t, body)
	if header > 0 {
		t.notes = append(t.notes, fmt.Sprintf("The headings are read from row %d. Rows above it are not imported.", rows[header].Line))
	}
	for _, c := range out.columns {
		if !used[c.Index] {
			t.ignored = append(t.ignored, c.Name)
		}
	}
	t.tidyValues()
	mapped := map[int]bool{}
	for _, f := range []string{"price", "cost", "stock", "barcode", "sku", "id", "variant", "family"} {
		if c, ok := cols[f]; ok {
			mapped[c] = true
		}
	}
	for _, c := range options {
		mapped[c] = true
	}
	var columnNames []string
	for _, c := range out.columns {
		columnNames = append(columnNames, c.Name)
	}
	t.doubts = patternDoubts(&t, body, columnNames, mapped)
	out.table = t
	return out, true
}

var (
	// vendorFigure is a Shopify or Square heading over an amount or count.
	vendorFigure = regexp.MustCompile(`(?i)price|cost|quantity|\bqty\b`)
	// totalRow is "Total", "Grand Total:", "Total for Drinks" or "Drinks
	// Total".
	totalRow     = regexp.MustCompile(`(?i)^(?:(?:sub[ -]?)?totals?(?: (?:for|of|items?|units?|qty|quantity|products?)\b.*|\s*[:(].*)?|.+[\s:-]totals?\s*(?:\(.*\))?:?)$`)
	leadingTotal = regexp.MustCompile(`(?i)^(?:(?:grand|sub|report|store|department|dept|category|page)[ -]?)*totals?(?: (?:for|of|items?|units?|qty|quantity|products?)\b.*|\s*[:(].*)?$`)
	vendorAmount = regexp.MustCompile(`(?i)price|cost`)
)

// withCents reports an amount that ends in two decimals, wholeAmount one of
// up to three digits, and threeDigits one that starts with exactly three.
func withCents(v string) bool {
	n := len(v)
	return n >= 3 && (v[n-3] == '.' || v[n-3] == ',') && allDigits(v[n-2:])
}

func wholeAmount(v string) bool { return len(v) <= 3 && allDigits(v) }

func threeDigits(v string) bool {
	whole, cents, dot := strings.Cut(v, ".")
	return len(whole) == 3 && allDigits(whole) && (!dot || allDigits(cents))
}

func filledCells(r sheetimport.Row) (n int) {
	for _, c := range r.Cells {
		if c != "" {
			n++
		}
	}
	return n
}

// usualWidth is how many cells most rows of a CSV file have, or prefer when
// that is as common.
func usualWidth(rows []sheetimport.Row, prefer int) int {
	seen := map[int]int{}
	for _, r := range rows {
		seen[r.Width]++
	}
	usual := prefer
	for w, n := range seen {
		if n > seen[usual] || n == seen[usual] && usual != prefer && w < usual {
			usual = w
		}
	}
	return usual
}

// brokenLines says which lines of a CSV file, from the headings down, are
// damaged, or "". Every row has to have as many values as the headings: one
// more or less means that values are under the wrong headings. A workbook's
// cells can't move.
func brokenLines(rows []sheetimport.Row, header int) string {
	body := rows[header+1:]
	declared := 0
	if header >= 0 {
		declared = rows[header].Width
	}
	usual := usualWidth(body, declared)
	width, trailing, named := usual, false, usual
	if header >= 0 {
		head := rows[header]
		width = head.Width
		if len(head.Cells) < width {
			named = len(head.Cells) // the last headings are empty
		} else {
			named = width
		}
		// Only the headings, or only the rows, may end with a separator.
		// Then the rows still have to be like each other.
		trailing = usual == width+1
		if trailing || usual == width-1 && len(head.Cells) < width {
			width = usual
		}
	}
	var joined, uneven []string
	for _, r := range body {
		line := strconv.Itoa(r.Line)
		short := r.Width < width && (filledCells(r) == 1 && !strings.ContainsAny(strings.Join(r.Cells, ""), ",;\t") || isTotal(r.Cells))
		switch {
		case r.Width == 0, short: // a section's title or a total is often printed short
		case width > 1 && r.Joined >= width-1:
			joined = append(joined, line)
		case r.Width != width, trailing && len(r.Cells) == width, named < width && len(r.Cells) > named:
			uneven = append(uneven, line)
		}
	}
	const remedy = " Nothing was added. Correct the file, or open your original list and save it as an Excel file (.xlsx)"
	switch {
	case len(joined) > 0:
		return "several rows look joined into one, starting at " + lineList(joined) + ". A quotation mark (\") that doesn't belong there does this, or a long description on several lines." + remedy
	case len(uneven) > 0:
		return lineList(uneven) + " " + plural(len(uneven), "doesn't", "don't") + " have the same number of values as the headings, so prices and names could end up in the wrong columns. A comma inside a name or an amount, without quotation marks around it, does this, or empty cells left off at the end of a line." + remedy
	}
	return ""
}

// lineList is "line 4" or "lines 4, 9, 12, 15, 21 and 30 more".
func lineList(lines []string) string {
	s := plural(len(lines), "line ", "lines ") + strings.Join(lines[:min(len(lines), 5)], ", ")
	if len(lines) > 5 {
		s += fmt.Sprintf(" and %d more", len(lines)-5)
	}
	return s
}

// isTotal reports a line that starts with the word for a total.
func isTotal(cells []string) bool {
	for _, c := range cells {
		if c != "" {
			return len(c) <= 200 && leadingTotal.MatchString(c)
		}
	}
	return false
}

// shortLine reports a CSV line with fewer values than the headings.
func shortLine(r sheetimport.Row, header int, rows []sheetimport.Row) bool {
	return header >= 0 && r.Width < rows[header].Width
}

// splitAmounts points out rows of a CSV file that may hold half an amount in
// one of the columns: a price of 1 next to a 250 in a file whose prices have
// cents, or next to a 250.00 where the others are counts. They are complete
// rows, and many are right, so the owner decides.
func splitAmounts(columns []int, body []sheetimport.Row) []string {
	mostlyCents := func(c int) bool {
		cents, filled := 0, 0
		for _, r := range body {
			if c < len(r.Cells) && r.Cells[c] != "" {
				filled++
				if withCents(bareAmount(r.Cells[c])) {
					cents++
				}
			}
		}
		return cents*2 > filled
	}
	var lines []string
	seen := map[int]bool{}
	slices.Sort(columns)
	for _, c := range slices.Compact(columns) {
		cents, next := mostlyCents(c), mostlyCents(c+1)
		for _, r := range body {
			if r.Width == 0 || seen[r.Line] || c+1 >= len(r.Cells) || !wholeAmount(bareAmount(r.Cells[c])) || !threeDigits(bareAmount(r.Cells[c+1])) {
				continue
			}
			if cents || !next && withCents(bareAmount(r.Cells[c+1])) {
				seen[r.Line] = true
				lines = append(lines, strconv.Itoa(r.Line))
			}
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return []string{"Check " + lineList(lines) + ": a whole amount next to a three-digit number. If your list says something like 1,250.00 there, the comma cut it in two."}
}

// bareAmount is an amount without its currency.
func bareAmount(v string) string {
	if v = strings.TrimSpace(v); v != "" && (v[0] < '0' || v[0] > '9') { // most have no currency, and a wide list has millions
		v = currencyMark.ReplaceAllString(v, "$1")
	}
	return strings.TrimRight(v, " $€£₹")
}

// exactNumber is a cell for reading as a figure. A fraction that Excel stores
// as a number gets four decimals or more, which nothing takes for a dot
// between thousands or for a sign of how the owner types decimals.
func exactNumber(r sheetimport.Row, c int) string {
	v := r.Cells[c]
	if c >= len(r.Numbers) || !r.Numbers[c] {
		return v
	}
	if i := strings.IndexByte(v, '.'); i >= 0 {
		v += strings.Repeat("0", max(0, 4-(len(v)-i-1)))
	}
	return v
}

// priceList reports columns that can't add a product, having no name, but
// can update the ones there are: a code and a detail to change.
func priceList(cols map[string]int) bool {
	has := func(fields ...string) bool {
		return slices.ContainsFunc(fields, func(f string) bool { _, ok := cols[f]; return ok })
	}
	return hasCode(cols) && has(ImportUpdatable...)
}

func hasCode(cols map[string]int) bool {
	_, sku := cols["sku"]
	_, barcode := cols["barcode"]
	_, id := cols["id"]
	return sku || barcode || id
}

// headerRow finds the row of headings: the one of the first ten with the
// most recognised headings, at least two or the product's name. Titles and
// dates above it are common. Otherwise it is the first row with more than
// one cell filled in, since one word such as "Available" proves nothing.
func headerRow(rows []sheetimport.Row) int {
	best, most := bestHeader(rows)
	if most > 0 {
		return best
	}
	usual := usualWidth(rows, 0)
	for i, r := range rows[:min(len(rows), 10)] {
		if filledCells(r) > 1 && r.Width == usual { // not a title above them
			return i
		}
	}
	for i, r := range rows[:min(len(rows), 10)] {
		if filledCells(r) > 1 {
			return i
		}
	}
	return 0
}

// bestHeader is the row with the most recognised headings and how many, or
// 0 when no row has enough.
func bestHeader(rows []sheetimport.Row) (best, most int) {
	for i, r := range rows[:min(len(rows), 10)] {
		found := map[string]bool{}
		for _, c := range r.Cells {
			if f := headingOf(c).field; f != "" {
				found[f] = true
			}
		}
		if len(found) > most && (len(found) > 1 || found["name"]) {
			best, most = i, len(found)
		}
	}
	return best, most
}

// chooseSheet picks the worksheet whose headings are recognised best, the
// first of equals: a cover page often comes before the products. It names
// the others that hold something.
func chooseSheet(sheets []sheetimport.Sheet) (chosen sheetimport.Sheet, others []string) {
	at, most := 0, -1
	for n, s := range sheets {
		if s.Rows == nil {
			continue
		}
		if _, found := bestHeader(s.Rows); found > most {
			at, most = n, found
		}
	}
	for n, s := range sheets {
		if n != at {
			others = append(others, s.Name)
		}
	}
	return sheets[at], others
}

// importColumnsOf lists the file's columns that have a heading or a value.
func importColumnsOf(names []string, body []sheetimport.Row) []ImportColumn {
	width := len(names)
	for _, r := range body {
		width = max(width, len(r.Cells))
	}
	out := make([]ImportColumn, width)
	for i := range out {
		out[i] = ImportColumn{Index: i, Name: "Column " + columnLetters(i)}
		if i < len(names) && names[i] != "" {
			out[i].Name, _ = cutRunes(names[i], 60)
		}
	}
	for _, r := range body[:min(len(body), 200)] {
		for i, v := range r.Cells {
			if v != "" && len(out[i].Samples) < 3 {
				v, _ = cutRunes(strings.Join(strings.Fields(v), " "), 40)
				if !slices.Contains(out[i].Samples, v) {
					out[i].Samples = append(out[i].Samples, v)
				}
			}
		}
	}
	return out
}

func columnLetters(i int) string {
	s := ""
	for i++; i > 0; i = (i - 1) / 26 {
		s = string(rune('A'+(i-1)%26)) + s
	}
	return s
}

// guessColumns matches headings to fields. When two columns could be the
// same detail, one with values comes before an empty one, then the surer
// heading, then the first.
func guessColumns(names []string, body []sheetimport.Row) map[string]int {
	cols, ranks := map[string]int{}, map[string]int{}
	for i, n := range names {
		h := headingOf(n)
		if h.field == "" {
			continue
		}
		if !slices.ContainsFunc(body, func(r sheetimport.Row) bool { return i < len(r.Cells) && r.Cells[i] != "" }) {
			h.rank += 1000
		}
		if best, taken := ranks[h.field]; !taken || h.rank < best {
			cols[h.field], ranks[h.field] = i, h.rank
		}
	}
	// Registers often put the product's name under "Description", next to
	// an "Item" column that holds a number.
	desc, hasDesc := cols["description"]
	name, hasName := cols["name"]
	if hasDesc && (!hasName && mostlyFilled(body, desc) || hasName && mostlyDigits(body, name)) {
		if _, hasSKU := cols["sku"]; hasName && !hasSKU {
			cols["sku"] = name
		}
		cols["name"] = desc
		delete(cols, "description")
	}
	return cols
}

// mostlyFilled reports a column that nearly every row with several values
// has something in, as products' names do and remarks about them don't.
func mostlyFilled(body []sheetimport.Row, col int) bool {
	rows, filled := 0, 0
	for _, r := range body {
		if filledCells(r) > 1 {
			rows++
			if col < len(r.Cells) && r.Cells[col] != "" {
				filled++
			}
		}
	}
	return filled*10 >= rows*8
}

func mostlyDigits(body []sheetimport.Row, col int) bool {
	filled, digits := 0, 0
	for _, r := range body[:min(len(body), 100)] {
		if col < len(r.Cells) && r.Cells[col] != "" {
			filled++
			if allDigits(strings.ReplaceAll(r.Cells[col], "-", "")) {
				digits++
			}
		}
	}
	return filled > 0 && digits*10 >= filled*8
}

func allDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

var (
	// currencyMark is a currency before an amount. Other letters are left
	// alone, so "ea 5.00" and "cs 24.00" are refused, not guessed.
	currencyMark = regexp.MustCompile(`^(?i:US\s?\$|CA\s?\$|USD|CAD|NPR|INR|EUR|GBP|AUD|Rs\.?|[$€£₹])\s*(\.?\d)`)
	// Amounts written with a decimal comma: "2,99" and "1.250,00". A comma
	// or dot that groups thousands is always followed by three digits.
	decimalComma = regexp.MustCompile(`^(?:\d+,\d{1,2}|0,\d{1,4})$`)
	dotGrouped   = regexp.MustCompile(`^[1-9]\d{0,2}(?:\.\d{3})+(?:,\d{1,4})?$`)
	plainDecimal = regexp.MustCompile(`^\d*\.(?:\d{1,2}|\d{4,})$`) // can't be anything else
	decimalDot   = regexp.MustCompile(`\.\d{1,2}$`)
	sheetError   = regexp.MustCompile(`^#(?:FORMULA!|REF!|N/A|VALUE!|NAME\?|DIV/0!|NUM!|NULL!)$`)
	// shortenedCode is a long number as Excel writes it in a narrow CSV column.
	shortenedCode = regexp.MustCompile(`^\d(?:\.\d+)?[eE]\+\d+$`)
	blankCell     = map[string]bool{"-": true, "--": true, "n/a": true, "na": true, "none": true, "null": true}
)

// tidyValues repairs what registers and spreadsheets do to values, so the
// owner doesn't have to edit the file. Anything that changes a figure is
// said in the notes, which the preview shows.
func (t *importTable) tidyValues() {
	t.byName = true
	// Rows that won't be added don't count in the notes.
	out := func(n int) bool { return t.skipped[n] != "" }
	edit := func(field string, f func(string) string) {
		c, ok := t.cols[field]
		if !ok {
			return
		}
		for _, rec := range t.body {
			if rec[c] = strings.TrimSpace(rec[c]); rec[c] != "" {
				rec[c] = f(rec[c])
			}
		}
	}
	note := func(n int, one, many string) {
		if n > 0 {
			t.notes = append(t.notes, fmt.Sprintf("%d %s", n, plural(n, one, many)))
		}
	}
	// The export puts ' before a text that a spreadsheet would run as a
	// formula. It is not part of the text.
	if c, ok := t.cols["id"]; ok && slices.ContainsFunc(t.body, func(rec []string) bool { return rec[c] != "" }) {
		for _, f := range []string{"name", "brand", "description", "category", "sku"} {
			edit(f, func(v string) string {
				if len(v) > 1 && v[0] == '\'' && strings.ContainsRune("=+-@", rune(v[1])) {
					return v[1:]
				}
				return v
			})
		}
	}
	blanked := 0
	for f := range t.cols {
		switch f {
		case "price", "cost", "stock": // refused below, never read as zero
		default:
			edit(f, func(v string) string {
				if sheetError.MatchString(v) {
					blanked++
					return ""
				}
				return v
			})
		}
	}
	note(blanked, "value is an error in your file, such as #REF!. It is left blank.", "values are errors in your file, such as #REF!. They are left blank.")
	// Which mark the file uses for decimals is decided over all its figures:
	// a column of whole stock counts can't show it alone.
	commas, dots := 0, 0
	marks := map[string]bool{} // currencies named beside amounts
	figures := []string{"price", "cost", "stock"}
	for _, f := range figures {
		edit(f, func(v string) string {
			if bare := currencyMark.ReplaceAllString(v, "$1"); bare != v {
				if m := strings.ToUpper(strings.Trim(strings.TrimSuffix(v, bare), " .")); m != "" {
					marks[m] = true
				}
				v = bare
			}
			switch {
			case decimalComma.MatchString(v) || dotGrouped.MatchString(v) && strings.Contains(v, ","):
				commas++
			case decimalDot.MatchString(v):
				dots++
			}
			return v
		})
	}
	// Each becomes a plain "1250.00", or stays as it is when it could only
	// be guessed at, which refuses the row. A stray "2,99" among many
	// amounts with a dot is a typo, not the file's way of writing.
	dotted := commas == 0 || dots > 10*commas
	for _, f := range figures {
		edit(f, func(v string) string {
			plain := strings.Replace(strings.ReplaceAll(v, ".", ""), ",", ".", 1)
			switch {
			case blankCell[strings.ToLower(v)], f != "stock" && blankCell[strings.Trim(v, "$€£₹ ")]: // Excel's accounting format shows 0 as "$ -"
				return ""
			case decimalComma.MatchString(v), dotGrouped.MatchString(v) && (strings.Contains(v, ",") || commas > 1 && dots == 0):
				return plain
			case dotted, plainDecimal.MatchString(v), grouped.MatchString(v) && strings.Contains(v, "."):
				return ungroup(v)
			case strings.ContainsAny(v, ",."):
				return v + " (unclear)" // "1,250" or "1.250" among "2,99" and "2.50"
			}
			return v
		})
	}
	t.marks = slices.Sorted(maps.Keys(marks))
	count := func(field string, is func(string) bool) (n int) {
		c, ok := t.cols[field]
		if !ok {
			return 0
		}
		for i, rec := range t.body {
			if !out(i) && is(rec[c]) {
				n++
			}
		}
		return n
	}
	note(count("price", func(v string) bool { return v == "" }), "product has no price in your file. A new one gets a price of 0.", "products have no price in your file. New ones get a price of 0.")
	for _, f := range []string{"cost", "stock"} { // blank ones, when the file has the column
		if n := count(f, func(v string) bool { return v == "" }); n < count(f, func(string) bool { return true }) {
			note(n, "product has no "+f+" in your file. A new one gets 0.", "products have no "+f+" in your file. New ones get 0.")
		}
	}
	fine := func(v string) bool {
		f, err := strconv.ParseFloat(v, 64)
		return err == nil && math.Abs(f*100-math.Round(f*100)) > 1e-6
	}
	note(count("price", fine)+count("cost", fine), "price or cost has more than two decimals. It is rounded to the cent.", "prices or costs have more than two decimals. They are rounded to the cent.")

	negative := 0
	edit("stock", func(v string) string {
		n, whole := wholeQuantity(v)
		switch {
		case !whole:
			return v
		case n < 0:
			negative++
			return "" // 0 for a new product, no change to one there is
		}
		return strconv.Itoa(n)
	})
	note(negative, "product has stock below zero in your file. A new one gets 0, and one you already have keeps its stock.", "products have stock below zero in your file. New ones get 0, and those you already have keep their stock.")

	code := func(v string) string {
		if blankCell[strings.ToLower(v)] || strings.Trim(v, "0") == "" {
			return ""
		}
		return v
	}
	spaced := 0
	edit("sku", func(v string) string {
		if v = code(v); strings.ContainsAny(v, " \t\n") {
			spaced++
			v = strings.Join(strings.Fields(v), "-")
		}
		return v
	})
	note(spaced, "SKU has a space in it. The space becomes a hyphen.", "SKUs have a space in them. The space becomes a hyphen.")

	// Several barcodes in one cell each become one of the product's.
	if b, ok := t.cols["barcode"]; ok {
		more := t.cols["barcodes"]
		for _, rec := range t.body {
			parts := strings.FieldsFunc(rec[b], func(r rune) bool { return strings.ContainsRune(" ,;|\n\t", r) })
			if len(parts) > 1 && !slices.ContainsFunc(parts, func(p string) bool { return len(p) < 8 || !allDigits(p) }) {
				rec[b], rec[more] = "", strings.Join(parts, "\n")
			}
		}
	}
	edit("barcode", func(v string) string {
		// A printed barcode's groups of digits, and Excel's leading quote.
		v = strings.TrimPrefix(v, "'")
		if bare := strings.NewReplacer(" ", "", "-", "").Replace(v); allDigits(bare) {
			v = bare
		}
		return code(v)
	})
	t.trimPadding(note)
	t.restoreZeros(note)

	// A barcode that is also the SKU scans already.
	if b, ok := t.cols["barcode"]; ok {
		if s, ok := t.cols["sku"]; ok {
			for _, rec := range t.body {
				if strings.EqualFold(rec[b], rec[s]) {
					rec[b] = ""
				}
			}
		}
	}
	// AumKeeper has no supplier on a product yet, so it is kept as a
	// specification, which the Products search finds.
	if s, ok := t.cols["supplier"]; ok {
		spec := t.cols["specifications"]
		for _, rec := range t.body {
			if v := strings.Join(strings.Fields(strings.ReplaceAll(rec[s], ":", " ")), " "); v != "" && !strings.Contains(strings.ToLower(rec[spec]), "supplier:") {
				rec[spec] = strings.TrimSpace(rec[spec] + "\nSupplier: " + v)
			}
		}
	}
}

// eachBarcode calls f with every barcode of low to high digits, and puts its
// answer in its place. added is false in a row that isn't imported.
func (t *importTable) eachBarcode(low, high int, f func(v string, added bool) string) {
	for _, field := range []string{"barcode", "barcodes"} {
		c, ok := t.cols[field]
		if !ok {
			continue
		}
		for n, rec := range t.body {
			if rec[c] == "" {
				continue
			}
			codes := strings.Split(rec[c], "\n")
			for i, v := range codes {
				if len(v) >= low && len(v) <= high && allDigits(v) {
					codes[i] = f(v, t.skipped[n] == "")
				}
			}
			rec[c] = strings.Join(codes, "\n")
		}
	}
}

// trimPadding takes away the zeros that some registers put before a 12-digit
// barcode to make it 13 or 14 digits long. It is the same number, but a
// scanner gives the 12 that are printed, and a scan finds only what is saved.
func (t *importTable) trimPadding(note func(int, string, string)) {
	padded := 0
	t.eachBarcode(13, 14, func(v string, added bool) string {
		if short := v[len(v)-12:]; strings.Trim(v[:len(v)-12], "0") == "" && validUPC(short) && strings.Trim(short, "0") != "" {
			if added {
				padded++
			}
			return short
		}
		return v
	})
	note(padded, "barcode had extra zeros in front of its 12 digits. They are left out, so that a scan finds it.", "barcodes had extra zeros in front of their 12 digits. They are left out, so that a scan finds them.")
}

// restoreZeros puts back the zeros a spreadsheet drops from the front of a
// barcode: most US barcodes start with one, and without it a scan doesn't
// find the product. It is done only when the check digit then works for
// nearly all of several codes of 9 to 11 digits in the file, so that codes
// which are really that long are left alone.
func (t *importTable) restoreZeros(note func(int, string, string)) {
	// Rows that aren't imported are evidence too, but the notes count only
	// the others.
	each := func(f func(string, bool) string) { t.eachBarcode(9, 11, f) }
	short, valid, shortAdded, validAdded := 0, 0, 0, 0
	full := func(v string) string { return strings.Repeat("0", 12-len(v)) + v }
	each(func(v string, added bool) string {
		short++
		if added {
			shortAdded++
		}
		if validUPC(full(v)) {
			valid++
			if added {
				validAdded++
			}
		}
		return v
	})
	// One code in ten passes by chance, so a few codes prove nothing.
	if short < 3 || short < 5 && valid < short || valid*10 < short*8 {
		const why = " A UPC has 12 digits: a spreadsheet may have dropped the zeros at the start, or the list leaves out the last digit. Compare one with the package, because a scan finds only the full number."
		note(shortAdded, "barcode has 9 to 11 digits."+why, "barcodes have 9 to 11 digits."+why)
		return
	}
	each(func(v string, _ bool) string {
		if f := full(v); validUPC(f) {
			return f
		}
		return v
	})
	note(validAdded, "barcode had lost the zeros at its start. They are put back.", "barcodes had lost the zeros at their start. They are put back.")
	note(shortAdded-validAdded, "other barcode has 9 to 11 digits and is left as it is. Check it.", "other barcodes have 9 to 11 digits and are left as they are. Check them.")
}

// validUPC checks a 12-digit barcode's last digit against the others.
func validUPC(s string) bool {
	sum := 0
	for i, c := range s {
		if d := int(c - '0'); i%2 == 0 {
			sum += 3 * d
		} else {
			sum += d
		}
	}
	return len(s) == 12 && sum%10 == 0
}
