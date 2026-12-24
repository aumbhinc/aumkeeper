package services

import (
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
)

// Vendor export files (#1104). An owner moving from Shopify or Square can
// upload the product file that system exports, unchanged. The file is
// recognised from its header row and converted into AumKeeper's own import
// columns, so it gets the same preview and the same de-duplication as any
// other import. This reads a file the owner uploads; it reaches no account
// and keeps nothing in sync.
//
// Column layouts, as documented by each vendor on 21 Dec 2026:
//   - Shopify, "Using CSV files to import and export products"
//     (help.shopify.com/en/manual/products/import-export/using-csv): Title,
//     URL handle, Description, Vendor, Product category, Type, Status, SKU,
//     Barcodes, Option1..3 name and value, Price, Cost per item, Inventory
//     quantity. Shopify keeps accepting its older column names, which older
//     exports still carry (listed in "Solutions to common product CSV import
//     problems"): Handle, Body (HTML), Variant SKU, Variant Barcode, Variant
//     Price, Variant Inventory Qty, Option1 Name and Option1 Value.
//   - Square, "Item import spreadsheet glossary" and "Bulk import items"
//     (squareup.com/help, articles 8211 and 5153): Token, Item name,
//     Variation name, SKU, Description, Category, Categories, Reporting
//     category, GTIN, Price, Archived, Default unit cost and one Current
//     quantity column per location.

// Names of the recognised export files, shown on the preview.
const (
	SourceShopify = "Shopify product export file"
	SourceSquare  = "Square item library export file"
)

// vendorFields are the AumKeeper import fields a vendor file is converted
// into. "barcodes" holds several barcodes, one per line, and "status" a
// product status; AumKeeper's own columns never produce either.
var vendorFields = []string{"name", "sku", "barcodes", "price", "cost", "stock", "family", "variant", "brand", "category", "description", "status"}

// vendorHeader finds columns by name, without case, remembering which
// columns are used so the rest can be listed as ignored.
type vendorHeader struct {
	names []string
	index map[string]int
	used  map[int]bool
}

func newVendorHeader(header []string) *vendorHeader {
	h := &vendorHeader{index: map[string]int{}, used: map[int]bool{}}
	for i, name := range header {
		name = strings.TrimSpace(name)
		h.names = append(h.names, name)
		key := strings.ToLower(name)
		if _, dup := h.index[key]; !dup && key != "" {
			h.index[key] = i
		}
	}
	return h
}

func (h *vendorHeader) has(name string) bool {
	_, ok := h.index[name]
	return ok
}

// col returns the first of the named columns present, or -1, and marks it
// used. Later names are other spellings of the same column.
func (h *vendorHeader) col(names ...string) int {
	for _, n := range names {
		if i, ok := h.index[n]; ok {
			h.used[i] = true
			return i
		}
	}
	return -1
}

func (h *vendorHeader) ignored() []string {
	var out []string
	for i, n := range h.names {
		if !h.used[i] && n != "" {
			out = append(out, n)
		}
	}
	return out
}

func vendorCell(rec []string, i int) string {
	if i < 0 || i >= len(rec) {
		return ""
	}
	return strings.TrimSpace(rec[i])
}

// newVendorTable starts a table in the vendor fields.
func newVendorTable(source string) importTable {
	t := importTable{source: source, cols: map[string]int{}}
	for i, f := range vendorFields {
		t.cols[f] = i
	}
	return t
}

func (t *importTable) addRow(line int, values map[string]string) {
	rec := make([]string, len(vendorFields))
	for i, f := range vendorFields {
		rec[i] = values[f]
	}
	t.body = append(t.body, rec)
	t.lines = append(t.lines, line)
}

// vendorTable converts a Shopify or Square export file into AumKeeper's
// import columns. It reports false for any other file.
func vendorTable(records [][]string) (importTable, bool) {
	h := newVendorHeader(records[0])
	switch {
	case (h.has("url handle") || h.has("handle")) && h.has("title") && (h.has("price") || h.has("variant price")):
		return shopifyTable(h, records), true
	case h.has("item name") && (h.has("variation name") || h.has("token")):
		return squareTable(h, records), true
	}
	return importTable{}, false
}

func shopifyTable(h *vendorHeader, records [][]string) importTable {
	var (
		handle   = h.col("url handle", "handle")
		title    = h.col("title")
		desc     = h.col("description", "body (html)")
		vendor   = h.col("vendor")
		ptype    = h.col("type")
		pcat     = h.col("product category")
		status   = h.col("status")
		sku      = h.col("sku", "variant sku")
		barcodes = h.col("barcodes", "variant barcode")
		price    = h.col("price", "variant price")
		cost     = h.col("cost per item")
		stock    = h.col("inventory quantity", "variant inventory qty")
	)
	var optName, optValue [3]int
	for n := range 3 {
		optName[n] = h.col(fmt.Sprintf("option%d name", n+1))
		optValue[n] = h.col(fmt.Sprintf("option%d value", n+1))
	}
	t := newVendorTable(SourceShopify)

	// The first row of a product carries its title and details; the rows
	// for its other variants and images share its handle and leave them
	// blank.
	type product struct{ title, desc, vendor, category, status string }
	products := map[string]product{}
	imageRows := 0
	for n, rec := range records[1:] {
		line := n + 2
		cell := func(i int) string { return vendorCell(rec, i) }
		key := strings.ToLower(cell(handle))
		p, seen := products[key]
		if cell(title) != "" || !seen {
			p = product{
				title:    cell(title),
				desc:     htmlToText(cell(desc)),
				vendor:   cell(vendor),
				category: shopifyCategory(cell(ptype), cell(pcat)),
				status:   shopifyStatus(cell(status)),
			}
			if key != "" {
				products[key] = p
			}
		} else {
			var options string
			for k := range 3 {
				options += cell(optValue[k])
			}
			if options == "" && cell(sku) == "" && cell(barcodes) == "" && cell(price) == "" && cell(stock) == "" && cell(cost) == "" {
				imageRows++ // another image of the product above
				continue
			}
		}

		var parts []string
		for k := range 3 {
			v := cell(optValue[k])
			if v == "" || strings.EqualFold(v, "Default Title") || strings.EqualFold(cell(optName[k]), "Default Title") {
				continue
			}
			parts = append(parts, v)
		}
		variant := strings.Join(parts, " / ")
		row := map[string]string{
			"name": p.title, "sku": cell(sku), "price": cell(price), "cost": cell(cost),
			"stock": vendorStock(cell(stock)), "brand": p.vendor, "category": p.category,
			"description": p.desc, "status": p.status, "variant": variant,
			"barcodes": strings.Join(shopifyBarcodes(cell(barcodes), cell(sku)), "\n"),
		}
		if variant != "" {
			row["family"] = p.title
		}
		t.addRow(line, row)
	}
	t.ignored = h.ignored()
	if stock < 0 {
		t.notes = append(t.notes, "This file has no stock figures, so every product starts at 0. Shopify leaves them out for a store with several locations.")
	}
	if imageRows == 1 {
		t.notes = append(t.notes, "1 row that only adds a product image was left out. Images are not imported.")
	} else if imageRows > 1 {
		t.notes = append(t.notes, fmt.Sprintf("%d rows that only add a product image were left out. Images are not imported.", imageRows))
	}
	return t
}

// shopifyCategory prefers the merchant's own product type; otherwise it
// takes the last step of Shopify's standard category, such as "Mugs" from
// "Home & Garden > Kitchen & Dining > Tableware > Drinkware > Mugs".
func shopifyCategory(productType, standard string) string {
	if productType != "" {
		return productType
	}
	if i := strings.LastIndex(standard, ">"); i >= 0 {
		standard = standard[i+1:]
	}
	return strings.TrimSpace(standard)
}

func shopifyStatus(v string) string {
	switch strings.ToLower(v) {
	case "draft":
		return domain.ProductStatusDraft
	case "archived":
		return domain.ProductStatusArchived
	}
	return domain.ProductStatusActive
}

// shopifyBarcodes splits Shopify's Barcodes cell: values separated by
// semicolons, each optionally typed ("upc:012345678905"), with \; \: and \\
// escaping those characters. A barcode equal to the SKU is dropped, since
// the SKU already scans.
func shopifyBarcodes(v, sku string) []string {
	var out []string
	var cur strings.Builder
	typed := false // a colon has been seen in this value
	flush := func() {
		s := strings.TrimSpace(cur.String())
		cur.Reset()
		typed = false
		if s != "" && !strings.EqualFold(s, sku) {
			out = append(out, s)
		}
	}
	for i := 0; i < len(v); i++ {
		switch c := v[i]; {
		case c == '\\' && i+1 < len(v):
			i++
			cur.WriteByte(v[i])
		case c == ';':
			flush()
		case c == ':' && !typed && isBarcodeType(cur.String()):
			cur.Reset() // drop the type, keep the value
			typed = true
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

func isBarcodeType(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 12 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func squareTable(h *vendorHeader, records [][]string) importTable {
	var (
		item      = h.col("item name")
		variation = h.col("variation name")
		sku       = h.col("sku")
		desc      = h.col("description")
		reporting = h.col("reporting category")
		category  = h.col("category")
		multiple  = h.col("categories")
		gtin      = h.col("gtin")
		price     = h.col("price")
		cost      = h.col("default unit cost")
		archived  = h.col("archived")
	)
	// One "Current quantity <location>" column per location.
	var stockCols []int
	var locations []string
	for i, name := range h.names {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "current quantity") {
			h.used[i] = true
			stockCols = append(stockCols, i)
			loc := strings.Trim(strings.TrimSpace(name[len("current quantity"):]), "[]")
			if loc = strings.TrimSpace(loc); loc == "" {
				loc = name
			}
			locations = append(locations, loc)
		}
	}
	// One "Price <location>" column per location, for items that have another
	// price there.
	var priceCols []int
	for i, name := range h.names {
		if strings.HasPrefix(strings.ToLower(name), "price ") {
			priceCols = append(priceCols, i)
		}
	}
	otherPrice := 0
	t := newVendorTable(SourceSquare)

	// An item has one row per variation, each with the item's name.
	variations := map[string]int{}
	for _, rec := range records[1:] {
		variations[strings.ToLower(vendorCell(rec, item))]++
	}
	for n, rec := range records[1:] {
		cell := func(i int) string { return vendorCell(rec, i) }
		name, varName := cell(item), cell(variation)
		variant := ""
		if varName != "" && (variations[strings.ToLower(name)] > 1 || !strings.EqualFold(varName, "Regular")) {
			variant = varName
		}
		cat := cell(reporting)
		if cat == "" {
			cat = cell(category)
		}
		if cat == "" {
			cat, _, _ = strings.Cut(cell(multiple), ",")
			cat = strings.TrimSpace(cat)
		}
		p := cell(price)
		prices := map[string]bool{}
		for _, c := range priceCols {
			if v := cell(c); v != "" {
				prices[bareAmount(v)] = true
				if p == "" && len(prices) == 1 {
					p = v
				}
			}
		}
		if len(prices) > 1 || len(prices) == 1 && !prices[bareAmount(p)] {
			otherPrice++
		}
		if strings.EqualFold(p, "Variable") {
			p = "" // priced at the till; left at zero, as a blank price is
		}
		status := domain.ProductStatusActive
		if strings.EqualFold(cell(archived), "Y") {
			status = domain.ProductStatusArchived
		}
		var codes []string
		if g := cell(gtin); g != "" && !strings.EqualFold(g, cell(sku)) {
			codes = append(codes, g)
		}
		row := map[string]string{
			"name": name, "variant": variant, "sku": cell(sku), "barcodes": strings.Join(codes, "\n"),
			"price": p, "cost": cell(cost), "category": cat, "description": htmlToText(cell(desc)),
			"status": status, "stock": squareStock(rec, stockCols),
		}
		if variant != "" {
			row["family"] = name
		}
		t.addRow(n+2, row)
	}
	t.ignored = h.ignored()
	if otherPrice > 0 {
		t.notes = append(t.notes, fmt.Sprintf("%d %s a different price at one of your locations. The main Price is used, or else the first location's.", otherPrice, plural(otherPrice, "item has", "items have")))
	}
	switch len(locations) {
	case 0:
	case 1:
		t.notes = append(t.notes, "Opening stock comes from the Current quantity column for "+locations[0]+".")
	default:
		t.notes = append(t.notes, fmt.Sprintf("Opening stock is the total of the Current quantity columns for your %d locations (%s).", len(locations), strings.Join(locations, ", ")))
	}
	return t
}

// squareStock adds up a row's Current quantity columns. A value that is
// not a whole number, or a single cell beyond the opening stock limit, is
// passed on unchanged, so the row shows the usual opening stock error. The
// sum is checked before each addition, so it can never overflow and wrap
// round to a plausible figure (#1285).
func squareStock(rec []string, cols []int) string {
	if len(cols) == 0 {
		return ""
	}
	total, found := 0, false
	for _, c := range cols {
		v := vendorCell(rec, c)
		if v == "" {
			continue
		}
		if dotGrouped.MatchString(v) {
			if len(cols) == 1 {
				return v
			}
			return v + " (unclear)" // can't be added up
		}
		n, ok := wholeQuantity(v)
		if !ok {
			return v
		}
		// Both total and n lie within ±MaxImportStock here, so neither
		// the checks nor the sums below can overflow.
		if n > 0 && total > MaxImportStock-n {
			// The row shows the usual "too large" error.
			return strconv.Itoa(total + n)
		}
		if n < 0 && total < -MaxImportStock-n {
			// The row shows the usual "zero or more" error.
			return strconv.Itoa(total + n)
		}
		total += n
		found = true
	}
	if !found {
		return ""
	}
	return strconv.Itoa(total)
}

// vendorStock turns "12.00" into "12"; anything else is passed on.
func vendorStock(v string) string {
	if dotGrouped.MatchString(v) {
		return v // 1 or 1000: decided later over the whole file, or refused
	}
	if n, ok := wholeQuantity(v); ok {
		return strconv.Itoa(n)
	}
	return v
}

// wholeQuantity reads a whole-number quantity such as "12", "1,200" or
// "12.00". A figure beyond ±MaxImportStock is refused, so callers never
// add up numbers large enough to overflow (#1285); the caller passes the
// original text on and the row shows the usual opening stock error.
func wholeQuantity(v string) (int, bool) {
	v = ungroup(strings.TrimSpace(v))
	if n, err := strconv.Atoi(v); err == nil {
		if n > MaxImportStock || n < -MaxImportStock {
			return 0, false
		}
		return n, true
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || strings.ContainsAny(v, "eExX") || f != math.Trunc(f) || math.Abs(f) > MaxImportStock {
		return 0, false
	}
	return int(f), true
}

// htmlBreaks are the elements that start a new line in plain text.
var htmlBreaks = map[string]bool{
	"br": true, "p": true, "div": true, "li": true, "ul": true, "ol": true, "tr": true, "table": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "blockquote": true, "section": true, "article": true, "hr": true,
}

// htmlToText turns an HTML product description into plain text: tags are
// removed, block elements and line breaks become new lines, list items
// start with a bullet, scripts, styles and comments are dropped, and
// entities such as &amp; are decoded. Text with no tags is only decoded.
func htmlToText(s string) string {
	if !hasHTMLTag(s) {
		return strings.TrimSpace(html.UnescapeString(s))
	}
	// In HTML, line breaks in the source are only spaces.
	s = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(s)
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '<' || !startsTag(s[i+1:]) {
			b.WriteByte(s[i])
			i++
			continue
		}
		if strings.HasPrefix(s[i:], "<!--") {
			end := strings.Index(s[i+4:], "-->")
			if end < 0 {
				break
			}
			i += 4 + end + 3
			continue
		}
		end := strings.IndexByte(s[i:], '>')
		if end < 0 {
			break // an unfinished tag at the end
		}
		tag := strings.ToLower(s[i+1 : i+end])
		i += end + 1
		closing := strings.HasPrefix(tag, "/")
		name := strings.TrimLeft(tag, "/!")
		if j := strings.IndexAny(name, " \t/"); j >= 0 {
			name = name[:j]
		}
		if !closing && (name == "script" || name == "style") {
			if j := indexClosingTag(s[i:], name); j >= 0 {
				i += j
			} else {
				i = len(s)
			}
			continue
		}
		switch {
		case name == "li" && !closing:
			b.WriteString("\n• ")
		case htmlBreaks[name]:
			b.WriteByte('\n')
		case name == "td" || name == "th":
			b.WriteByte(' ')
		}
	}
	var lines []string
	for _, line := range strings.Split(html.UnescapeString(b.String()), "\n") {
		if line = strings.Join(strings.Fields(line), " "); line != "" && line != "•" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// startsTag reports whether the text after a "<" begins a tag or comment,
// so a literal "<" such as "5 < 10" is kept.
func startsTag(s string) bool {
	if s == "" {
		return false
	}
	c := s[0]
	return c == '/' || c == '!' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// hasHTMLTag reports whether s holds a tag: a "<" that starts one, with a
// ">" somewhere after it. One pass, however many "<" there are: descriptions
// come from an uploaded file.
func hasHTMLTag(s string) bool {
	last := strings.LastIndexByte(s, '>')
	for i := 0; i < last; i++ {
		if s[i] == '<' && startsTag(s[i+1:]) {
			return true
		}
	}
	return false
}

// indexClosingTag finds "</name" in s, ignoring case, or -1. It stops at the
// first match, so a file full of script tags is still read once.
func indexClosingTag(s, name string) int {
	for from := 0; ; {
		j := strings.Index(s[from:], "</")
		if j < 0 {
			return -1
		}
		at := from + j
		if end := at + 2 + len(name); end <= len(s) && strings.EqualFold(s[at+2:end], name) {
			return at
		}
		from = at + 2
	}
}
