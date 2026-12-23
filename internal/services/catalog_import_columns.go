package services

import (
	"fmt"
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
// NormalizeHeader writes them. Case cost and case price are left out on
// purpose: AumKeeper keeps the cost and price of one unit.
var importHeadings = func() map[string]string {
	out := map[string]string{}
	for field, names := range map[string]string{
		"name":           "name|product name|product|item name|item|product title|title|item title|product description|item description|menu item|article",
		"barcode":        "barcode|bar code|barcodes|upc|upc code|upc number|upc ean|ean|ean code|ean13|gtin|scan code|scancode|plu upc|upc plu|upc barcode|barcode number|product barcode|item barcode|primary barcode|primary upc",
		"sku":            "sku|sku number|item number|item no|item code|item id|product code|product number|product id|stock code|plu|plu code|plu number|code|style number|internal id",
		"price":          "price|selling price|retail price|sell price|sale price|unit price|retail|unit retail|price 1|regular price|reg price|current price|store price|default price|msrp|list price|price each|online price",
		"cost":           "cost|unit cost|cost price|purchase price|buy price|buying price|average cost|avg cost|average unit cost|last cost|cost per item|cost each|cost per unit|wholesale cost|default unit cost|supply price|item cost",
		"stock":          "stock|opening stock|quantity|qty|on hand|qty on hand|quantity on hand|in stock|current stock|stock on hand|stock quantity|stock qty|stock level|inventory|inventory quantity|qoh|oh|qty in stock|quantity in stock|units on hand|current quantity|available|count",
		"category":       "category|categories|department|dept|department name|dept name|category name|product category|product type|type|group|product group|class",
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
		for _, n := range strings.Split(names, "|") {
			out[n] = field
		}
	}
	return out
}()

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

	if !m.Custom && header >= 0 {
		records := make([][]string, 0, len(body)+1)
		for _, r := range rows[header:] {
			records = append(records, r.Cells)
		}
		if t, vendor := vendorTable(records); vendor {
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
	t := importTable{cols: map[string]int{}}
	for i, f := range ImportFields {
		t.cols[f.Key] = i
	}
	for _, r := range body {
		rec := make([]string, len(ImportFields))
		for i, f := range ImportFields {
			if c, mapped := cols[f.Key]; mapped && c < len(r.Cells) {
				rec[i] = r.Cells[c]
			}
		}
		t.body = append(t.body, rec)
		t.lines = append(t.lines, r.Line)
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

// headerRow finds the row of headings: the one of the first ten with the
// most recognised headings. Titles and dates above it are common. With none
// recognised it is the first row with more than one cell filled in.
func headerRow(rows []sheetimport.Row) int {
	best, most, wide := 0, 0, -1
	for i, r := range rows[:min(len(rows), 10)] {
		found := map[string]bool{}
		filled := 0
		for _, c := range r.Cells {
			if c != "" {
				filled++
			}
			if f := importHeadings[sheetimport.NormalizeHeader(c)]; f != "" {
				found[f] = true
			}
		}
		if len(found) > most {
			best, most = i, len(found)
		}
		if wide < 0 && filled > 1 {
			wide = i
		}
	}
	if most == 0 && wide > 0 {
		return wide
	}
	return best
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

// guessColumns matches headings to fields. The first column wins when two
// have the same meaning.
func guessColumns(names []string, body []sheetimport.Row) map[string]int {
	cols := map[string]int{}
	for i, n := range names {
		if f := importHeadings[sheetimport.NormalizeHeader(n)]; f != "" {
			if _, taken := cols[f]; !taken {
				cols[f] = i
			}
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
	// currencyMark is a currency before an amount: "$", "USD " or "Rs. ".
	currencyMark = regexp.MustCompile(`^(?:[A-Za-z]{2,3}\.?\s*\$?|[$€£₹])\s*(\.?\d)`)
	// decimalComma is an amount such as "2,99". A comma that groups
	// thousands is always followed by three digits.
	decimalComma = regexp.MustCompile(`^\d+,\d{1,2}$`)
	// shortenedCode is a long number as Excel writes it in a narrow CSV column.
	shortenedCode = regexp.MustCompile(`^\d(?:\.\d+)?[eE]\+\d+$`)
	blankCell     = map[string]bool{"-": true, "--": true, "n/a": true, "na": true, "none": true, "null": true}
)

// tidyValues repairs what registers and spreadsheets do to values, so the
// owner doesn't have to edit the file. Anything that changes a figure is
// said in the notes, which the preview shows.
func (t *importTable) tidyValues() {
	t.byName = true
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
	amount := func(v string) string {
		if blankCell[strings.ToLower(v)] {
			return ""
		}
		v = currencyMark.ReplaceAllString(v, "$1")
		if decimalComma.MatchString(v) {
			v = strings.Replace(v, ",", ".", 1)
		}
		return v
	}
	edit("price", amount)
	edit("cost", amount)

	negative := 0
	edit("stock", func(v string) string {
		if blankCell[strings.ToLower(v)] {
			return ""
		}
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
// nearly all the column's 10 and 11 digit codes, so that codes which are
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
	if short == 0 || valid*10 < short*8 {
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
