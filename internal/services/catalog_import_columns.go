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
}

// importHeadings are the column headings recognised for each field, as
// NormalizeHeader writes them, the surest first. Case cost and case price
// are left out on purpose: AumKeeper keeps the cost and price of one unit.
var importHeadings = func() map[string]importHeading {
	out := map[string]importHeading{}
	for field, names := range map[string]string{
		"name":           "name|product name|product|item name|item|product title|title|item title|product description|item description|menu item|article",
		"barcode":        "barcode|bar code|barcodes|upc|upc code|upc number|upc ean|ean|ean code|ean13|gtin|scan code|scancode|plu upc|upc plu|upc barcode|barcode number|product barcode|item barcode|primary barcode|primary upc",
		"sku":            "sku|sku number|item number|item no|item code|item id|product code|product number|product id|stock code|plu|plu code|plu number|code|style number|internal id",
		"price":          "price|selling price|retail price|sell price|regular price|unit price|retail|unit retail|price 1|reg price|current price|store price|default price|price each|list price|msrp|online price|sale price",
		"cost":           "cost|unit cost|cost price|purchase price|buy price|buying price|average cost|avg cost|average unit cost|last cost|cost per item|cost each|cost per unit|wholesale cost|default unit cost|supply price|item cost",
		"stock":          "stock|opening stock|quantity|qty|on hand|qty on hand|quantity on hand|in stock|current stock|stock on hand|stock quantity|stock qty|stock level|inventory|inventory quantity|qoh|oh|qty in stock|quantity in stock|units on hand|current quantity|available|count",
		"category":       "category|category name|product category|categories|department|department name|dept|dept name|product group|group|product type|class|type",
		"supplier":       "supplier|supplier name|vendor|vendor name|primary vendor|primary supplier|default vendor|distributor|preferred vendor",
		"brand":          "brand|brand name",
		"description":    "description|long description|details|notes",
		"unit":           "unit|unit of measure|uom|unit type|sold by",
		"family":         "family|product family",
		"variant":        "variant|variation|variation name|variant name",
		"manufacturer":   "manufacturer|mfr|maker",
		"part":           "part number|part no|mpn|manufacturer part number|mfr part number",
		"specifications": "specifications|specs|attributes",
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
	x := importHeadings[sheetimport.NormalizeHeader(h)]
	switch x.field {
	case "price", "cost", "stock", "barcode":
		if aboutMany(h, x.field == "price" || x.field == "cost") || x.field == "price" && strings.Contains(strings.ToLower(h), "wholesale") || strings.HasSuffix(strings.TrimSpace(h), "?") {
			return importHeading{}
		}
	}
	return x
}

// ImportMapping is how an owner's file is read. The zero value recognises
// the columns.
type ImportMapping struct {
	// Custom: Columns was chosen by the owner, by column number from 0.
	Custom bool `json:"custom,omitempty"`
	// NoHeader: the first row is already a product.
	NoHeader bool           `json:"noHeader,omitempty"`
	Columns  map[string]int `json:"columns,omitempty"`
}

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
		names = rows[header].Cells
	}
	out.columns = importColumnsOf(names, body)
	damaged := damagedRows(rows, header)

	if !m.Custom && header >= 0 {
		records := make([][]string, 0, len(body)+1)
		for _, r := range rows[header:] {
			rec := slices.Clone(r.Cells)
			for c := range rec {
				if c < len(names) && vendorFigure.MatchString(names[c]) {
					rec[c] = exactNumber(r, c)
				}
			}
			records = append(records, rec)
		}
		if t, vendor := vendorTable(records); vendor {
			// A converted row draws on others, so one damaged row can
			// spoil several.
			for n, r := range body {
				if why := damaged[n]; why == reasonMoved || why == reasonSwallowed {
					out.broken = fmt.Sprintf("line %d is damaged. %s", r.Line, why)
					return out, false
				}
			}
			for i, l := range t.lines {
				t.lines[i] = rows[header+l-1].Line
			}
			t.tidyValues()
			out.table, out.mapping = t, m
			return out, true
		}
	}
	if !m.Custom {
		m.Columns = guessColumns(names, body)
	}
	cols := map[string]int{}
	used := map[int]bool{}
	for _, f := range ImportFields {
		if c, chosen := m.Columns[f.Key]; chosen && c >= 0 && c < len(out.columns) {
			cols[f.Key] = c
			used[c] = true
		}
	}
	m.Columns = cols
	out.mapping = m
	if _, named := cols["name"]; !named {
		return out, false
	}
	t := importTable{cols: map[string]int{"barcodes": len(ImportFields)}}
	for i, f := range ImportFields {
		t.cols[f.Key] = i
	}
	t.refused, t.skipped = map[int]string{}, map[int]string{}
	priced := 0
	for n, r := range body {
		rec := make([]string, len(ImportFields)+1)
		for i, f := range ImportFields {
			if c, mapped := cols[f.Key]; mapped && c < len(r.Cells) {
				rec[i] = r.Cells[c]
				if f.Key == "price" || f.Key == "cost" || f.Key == "stock" {
					rec[i] = exactNumber(r, c)
				}
			}
		}
		if rec[t.cols["price"]] != "" {
			priced++
		}
		t.body = append(t.body, rec)
		t.lines = append(t.lines, r.Line)
		for _, f := range []string{"name", "sku", "barcode", "price", "cost", "stock"} {
			if r.Width > 0 && swallowedLine.MatchString(rec[t.cols[f]]) {
				t.refused[n] = reasonSwallowed
			}
		}
		if why := damaged[n]; why != "" {
			t.refused[n] = why
		}
	}
	// Registers print section names and totals between the products.
	sections := map[string]bool{}
	for n, rec := range t.body {
		sections[strings.ToLower(rec[t.cols["category"]])] = true
		if filledCells(body[n]) == 1 {
			sections[strings.ToLower(rec[t.cols["name"]])] = true
		}
	}
	for n, rec := range t.body {
		name := rec[t.cols["name"]]
		of := sectionTotal.FindStringSubmatch(name) // "Drinks Total", but not "Colgate Total"
		switch {
		case rec[t.cols["sku"]] == "" && rec[t.cols["barcode"]] == "" && of != nil && sections[strings.ToLower(of[1])]:
			t.skipped[n] = "This looks like a total, not a product."
		case rec[t.cols["sku"]] == "" && rec[t.cols["barcode"]] == "" && totalRow.MatchString(name):
			t.skipped[n] = "This looks like a total, not a product."
		case priced*2 >= len(t.body) && name != "" && filledCells(body[n]) == 1:
			t.skipped[n] = "This row has only a name, like the title of a section. Give it a price if it is a product."
		}
	}
	if header > 0 {
		t.notes = append(t.notes, fmt.Sprintf("The headings are read from row %d. Rows above it are not imported.", rows[header].Line))
	}
	for _, c := range out.columns {
		if !used[c.Index] {
			t.ignored = append(t.ignored, c.Name)
		}
	}
	t.tidyValues()
	out.table = t
	return out, true
}

var (
	// vendorFigure is a Shopify or Square heading over an amount or count.
	vendorFigure = regexp.MustCompile(`(?i)price|cost|quantity|\bqty\b`)
	// swallowedLine is a line break followed by a line with separators.
	swallowedLine = regexp.MustCompile(`\n[^\n]*[,;\t]`)
	cutStart      = regexp.MustCompile(`^\$?\s?\d{1,3}$`)
	cutRest       = regexp.MustCompile(`^\d{3}(?:\.\d+)?$`)
	totalRow      = regexp.MustCompile(`(?i)^(?:(?:(?:grand|sub|report|store|department|dept|category|page)[ -]?)*totals?(?: (?:for|of|items?|units?|qty|quantity|products?)\b.*|\s*[:(].*)?)$`)
	sectionTotal  = regexp.MustCompile(`(?i)^(.+?)[\s:-]+totals?\s*:?$`)
)

func filledCells(r sheetimport.Row) (n int) {
	for _, c := range r.Cells {
		if c != "" {
			n++
		}
	}
	return n
}

const (
	reasonMoved     = "This row has more values than there are headings, so they may be in the wrong columns. A comma inside a name or price does this. Put quotation marks around that value, or save the list as an Excel file."
	reasonCut       = "An amount here may have been cut in two by its own comma, as when $1,250.00 becomes 1 and 250.00. Put quotation marks around it, or save the list as an Excel file."
	reasonSwallowed = "This row holds several lines of the file, so the products on them are missing. Look for a quotation mark that is opened and not closed, or save the list as an Excel file."
)

// damagedRows finds the rows of a CSV file, by position below the header,
// whose values can't be trusted to be under their own headings, with the
// reason. A workbook's cells can't move. A separator at the end of every
// line is common and harmless.
func damagedRows(rows []sheetimport.Row, header int) map[int]string {
	body := rows[header+1:]
	seen := map[int]int{}
	usual := 0
	for _, r := range body {
		if seen[r.Width]++; seen[r.Width] > seen[usual] || seen[r.Width] == seen[usual] && r.Width < usual {
			usual = r.Width
		}
	}
	allowed, named := usual, usual
	if header >= 0 {
		allowed, named = rows[header].Width, max(rows[header].Width, len(rows[header].Cells))
	}
	out := map[int]string{}
	for n, r := range body {
		switch {
		case r.Width == 0:
		case swallowed(r, allowed):
			out[n] = reasonSwallowed
		case len(r.Cells) > named, r.Width > allowed && r.Width != usual:
			out[n] = reasonMoved
		case r.Width > usual && cutAmount(r):
			out[n] = reasonCut
		}
	}
	return out
}

// cutAmount reports two cells side by side that read as one amount, such as
// "$1" and "250.00". On its own that is ordinary, a price beside a stock
// count, so it only matters in a row with more values than its neighbours.
func cutAmount(r sheetimport.Row) bool {
	for i := 1; i < len(r.Cells); i++ {
		if cutRest.MatchString(r.Cells[i]) && cutStart.MatchString(r.Cells[i-1]) {
			return true
		}
	}
	return false
}

// swallowed reports a cell with a whole line of the file inside it: one with
// as many separators as the headings have. A list of two columns can't be
// told from a description with a comma.
func swallowed(r sheetimport.Row, width int) bool {
	if width < 3 {
		return false
	}
	for _, c := range r.Cells {
		_, inner, ok := strings.Cut(c, "\n")
		for ok {
			var line string
			line, inner, ok = strings.Cut(inner, "\n")
			for _, sep := range []string{",", ";", "\t"} {
				if strings.Count(line, sep) >= width-1 {
					return true
				}
			}
		}
	}
	return false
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

// headerRow finds the row of headings: the one of the first ten with the
// most recognised headings, at least two or the product's name. Titles and
// dates above it are common. Otherwise it is the first row with more than
// one cell filled in, since one word such as "Available" proves nothing.
func headerRow(rows []sheetimport.Row) int {
	best, most := bestHeader(rows)
	if most > 0 {
		return best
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
	if hasDesc && (!hasName || mostlyDigits(body, name)) {
		if _, hasSKU := cols["sku"]; hasName && !hasSKU {
			cols["sku"] = name
		}
		cols["name"] = desc
		delete(cols, "description")
	}
	return cols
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
	out := func(n int) bool { return t.refused[n] != "" || t.skipped[n] != "" }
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
			case blankCell[strings.ToLower(v)]:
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
	note(count("price", func(v string) bool { return v == "" }), "product has no price in your file. Its price will be 0.", "products have no price in your file. Their price will be 0.")
	for _, f := range []string{"cost", "stock"} { // blank ones, when the file has the column
		if n := count(f, func(v string) bool { return v == "" }); n < count(f, func(string) bool { return true }) {
			note(n, "product has no "+f+" in your file. It will be 0.", "products have no "+f+" in your file. It will be 0.")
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
			return "0"
		}
		return strconv.Itoa(n)
	})
	note(negative, "product has stock below zero in your file. It starts at 0.", "products have stock below zero in your file. They start at 0.")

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

// restoreZeros puts back the zeros a spreadsheet drops from the front of a
// barcode: most US barcodes start with one, and without it a scan doesn't
// find the product. It is done only when the check digit then works for
// nearly all of several 10 and 11 digit codes in the column, so that codes which are
// really that long are left alone.
func (t *importTable) restoreZeros(note func(int, string, string)) {
	c, ok := t.cols["barcode"]
	if !ok {
		return
	}
	short, valid := 0, 0
	for _, rec := range t.body {
		if n := len(rec[c]); (n == 10 || n == 11) && allDigits(rec[c]) {
			short++
			if validUPC(strings.Repeat("0", 12-n) + rec[c]) {
				valid++
			}
		}
	}
	// One code in ten passes by chance, so a few codes prove nothing.
	if short < 3 || short < 5 && valid < short || valid*10 < short*8 {
		note(short, "barcode has 10 or 11 digits. If yours have 12, the spreadsheet dropped the zeros at the start: check it before you add it.", "barcodes have 10 or 11 digits. If yours have 12, the spreadsheet dropped the zeros at the start: check them before you add them.")
		return
	}
	for _, rec := range t.body {
		if n := len(rec[c]); (n == 10 || n == 11) && allDigits(rec[c]) {
			if full := strings.Repeat("0", 12-n) + rec[c]; validUPC(full) {
				rec[c] = full
			}
		}
	}
	note(valid, "barcode had lost the zeros at its start. They are put back.", "barcodes had lost the zeros at their start. They are put back.")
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
