package services

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"aumkeeper/internal/sheetimport"
)

// What real registers' and suppliers' lists need beyond their headings
// (#1395): a size in its own column, a price that is what the owner pays,
// stock per location. What can't be told is said in the notes.

var (
	// optionColumns tell apart products that share a name.
	optionColumns = regexp.MustCompile(`^(?:size|colou?r|flavou?r|scent|variant option (?:one|two|three) value|option ?[123] value|option value [123]|attribute [123])$`)
	// suggestedPrice is what a supplier suggests charging.
	suggestedPrice = regexp.MustCompile(`^(?:srp|msrp|msrp price|suggested retail|suggested retail price|retail|retail price|unit retail)$`)
	// plainPrice doesn't say whether the owner charges or pays it.
	plainPrice = regexp.MustCompile(`^(?:price|unit price|price each|list price|current price)$`)
	// oneUnit says that an amount is for one unit, or is what customers pay.
	oneUnit = regexp.MustCompile(`(?i)unit|each|retail|sell|srp|per item`)
	// suggestedOnly is a suggested price that is no other price's name.
	suggestedOnly = regexp.MustCompile(`^(?:srp|msrp|msrp price|suggested .*)$`)
	// storeStock and outletStock are the stock of a named store in a
	// Lightspeed list. notOnHand is a level to keep, or someone else's.
	storeStock  = regexp.MustCompile(`(?i).+ (?:quantity|qty)[ _]on[ _]hand$`)
	outletStock = regexp.MustCompile(`(?i)^inventory_.+`)
	notOnHand   = regexp.MustCompile(`(?i)\b(?:min|max|minimum|maximum|par|re-?order|safety|target|ideal|vendor'?s?|supplier'?s?|distributor'?s?|manufacturer'?s?|warehouse|dc|last|previous|prior|old)\b`)
	// anyStock is a column of a list of what somebody has.
	anyStock      = regexp.MustCompile(`(?i)stock|on[ _]?hand|\bqoh\b|\boh\b|inventory|qty|quantity|\bcount\b|\bunits\b`)
	vendorCode    = regexp.MustCompile(`(?i)^(?:title|item name|variation name|(?:variant )?sku|(?:variant )?barcodes?|gtin|option ?[123] value)$`)
	lightspeedRow = regexp.MustCompile(`(?i)^(?:supply_price|retail_price)$`)
	// dateValue is a date Excel stored for what was typed as "3-4", and
	// dateCode how it writes that in a CSV file.
	dateValue = regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)
	dateCode  = regexp.MustCompile(`^(?:\d{1,2}-(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)|(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)-\d\d)$`)
)

func filledColumn(body []sheetimport.Row, c int) bool {
	return slices.ContainsFunc(body, func(r sheetimport.Row) bool { return c < len(r.Cells) && r.Cells[c] != "" })
}

// keysOf are the headings as NormalizeHeader writes them.
func keysOf(names []string) []string {
	keys := make([]string, len(names))
	for i, n := range names {
		keys[i] = sheetimport.NormalizeHeader(n)
	}
	return keys
}

// inNote is a heading as a note shows it.
func inNote(h string) string {
	h, _ = cutRunes(h, 40)
	return h
}

// settleColumns completes the recognised columns from what else the list
// has. A column that could mean two things is left as it was or not used,
// and a note says so. unsure is why the selling price can't be told: then
// no product is added before the owner chooses it.
func settleColumns(cols map[string]int, names []string, body []sheetimport.Row) (notes []string, unsure string) {
	keys := keysOf(names)
	// Clover calls the UPC a product code, next to the SKU.
	if _, has := cols["barcode"]; !has {
		if c := slices.Index(keys, "product code"); c >= 0 && c != cols["sku"] && slices.Contains(keys, "sku") && mostlyBarcodes(body, c) {
			cols["barcode"] = c
		}
	}
	if c, has := cols["stock"]; has && keys[c] == "count" && slices.ContainsFunc(keys, supplierOnly.MatchString) && onlyPackSizes(body, c) {
		delete(cols, "stock")
		notes = append(notes, inNote(names[c])+" is not used, because it could be the pieces in a pack and not your stock. If it is your stock, choose it for Stock on hand below. Otherwise every product starts at 0.")
	} else if !has {
		if c, note := ownStock(names, body); note != "" {
			if notes = append(notes, note); c >= 0 {
				cols["stock"] = c
			}
		}
	}

	packs := slices.IndexFunc(names, func(n string) bool { return aboutMany(n, true) })
	price, priced := cols["price"]
	cost, costed := cols["cost"]
	if !priced {
		return notes, ""
	}
	if suggestedOnly.MatchString(keys[price]) {
		return append(notes, "Selling price is read from "+inNote(names[price])+", the price that is suggested to you. If you charge another price, choose its column below."), ""
	}
	if !costed && plainPrice.MatchString(keys[price]) {
		if s := slices.IndexFunc(keys, suggestedPrice.MatchString); s >= 0 && s != price && filledColumn(body, s) {
			own, suggested := inNote(names[price]), inNote(names[s])
			if (packs >= 0 || slices.ContainsFunc(keys, orderOnly.MatchString)) && !slices.ContainsFunc(names, func(n string) bool {
				return anyStock.MatchString(n) && !aboutMany(n, true) && !orderOnly.MatchString(sheetimport.NormalizeHeader(n))
			}) {
				// It could be a supplier's list, whose plain price is what
				// the owner pays.
				delete(cols, "price")
				unsure = "Your list has both " + own + " and " + suggested + ". Under “How your columns are read”, choose the one your customers pay for Selling price, then press Update."
				return append([]string{unsure}, notes...), unsure
			}
			return append(notes, fmt.Sprintf("Your list has both %s and %s. Selling price is read from %s. If that is what you pay, change it below.", own, suggested, own)), ""
		}
	}
	if packs >= 0 {
		var perUnit []string
		for _, c := range []struct {
			col int
			has bool
		}{{price, priced}, {cost, costed}} {
			if c.has && !oneUnit.MatchString(names[c.col]) {
				perUnit = append(perUnit, inNote(names[c.col]))
			}
		}
		if len(perUnit) > 0 {
			notes = append(notes, fmt.Sprintf("Your list has a column about cases or packs (%s). %s must be for one unit, not a whole case. Check the amounts below.", inNote(names[packs]), strings.Join(perUnit, " and ")))
		}
	}
	return notes, ""
}

// ownStock finds the one column with the stock of a named store, such as
// "Main St Quantity on Hand". The note says which it is, or that there are
// several.
func ownStock(names []string, body []sheetimport.Row) (col int, note string) {
	lightspeed := slices.ContainsFunc(names, lightspeedRow.MatchString)
	var places []int
	for i, n := range names {
		if (storeStock.MatchString(n) && !notOnHand.MatchString(n) || lightspeed && outletStock.MatchString(n)) && !aboutMany(n, false) && filledColumn(body, i) {
			places = append(places, i)
		}
	}
	switch len(places) {
	case 0:
		return -1, ""
	case 1:
		return places[0], "Stock on hand is read from " + inNote(names[places[0]]) + ". If that is not your own stock, change it below."
	}
	var of []string
	for _, c := range places[:min(len(places), 5)] {
		of = append(of, inNote(names[c]))
	}
	return -1, "Your list has stock for several locations (" + strings.Join(of, ", ") + "), so none is imported and every product starts at 0. Choose one of them for Stock on hand below, or count the stock later."
}

// mostlyBarcodes reports a column of codes as long as a barcode.
func mostlyBarcodes(body []sheetimport.Row, col int) bool {
	filled, codes := 0, 0
	for _, r := range body {
		if col < len(r.Cells) && r.Cells[col] != "" {
			filled++
			if v := r.Cells[col]; len(v) >= 8 && len(v) <= 14 && allDigits(v) {
				codes++
			}
		}
	}
	return filled > 0 && codes*10 >= filled*8
}

// optionsOf are the columns, such as Size, that tell products with the same
// name apart, when the list has such products. When they don't tell all of
// them apart, something else does, such as the brand: then there are none,
// so that no product is taken for another, and alike says so.
func optionsOf(names []string, body []sheetimport.Row, name int) (options []int, alike string) {
	for i, key := range keysOf(names) {
		if i != name && optionColumns.MatchString(key) && filledColumn(body, i) {
			options = append(options, i)
		}
	}
	if len(options) == 0 {
		return nil, ""
	}
	type product struct{ name, option string }
	lines, first := map[product]int{}, map[string]string{}
	differ := false
	for _, r := range body {
		if name >= len(r.Cells) || r.Cells[name] == "" || filledCells(r) == 1 || isTotal(r.Cells) {
			continue
		}
		plain := func(v string) string { return strings.ToLower(strings.Join(strings.Fields(v), " ")) }
		p := product{plain(r.Cells[name]), plain(optionText(r, options))}
		if line, twice := lines[p]; twice {
			if alike == "" {
				shown, _ := cutRunes(r.Cells[name], 40)
				alike = fmt.Sprintf("Rows %d and %d have the same name and the same %s (%s), so %s is not used. Products that share a name are told apart by their SKU or barcode only.",
					line, r.Line, inNote(names[options[0]]), shown, inNote(names[options[0]]))
			}
			continue
		}
		lines[p] = r.Line
		if was, seen := first[p.name]; seen && was != p.option {
			differ = true
		} else if !seen {
			first[p.name] = p.option
		}
	}
	switch {
	case !differ:
		return nil, ""
	case alike != "":
		return nil, alike
	}
	return options, ""
}

func optionText(r sheetimport.Row, options []int) string {
	var parts []string
	for _, c := range options {
		if c < len(r.Cells) && r.Cells[c] != "" && !blankCell[strings.ToLower(r.Cells[c])] {
			parts = append(parts, r.Cells[c])
		}
	}
	return strings.Join(parts, " / ")
}

// madeADate says that the spreadsheet turned a code, size or name of the
// row into a date, or is "". codes are the columns where a CSV file's
// "4-Mar" is taken for one too; in a workbook that is text the owner typed.
func madeADate(r sheetimport.Row, codes, texts []int) string {
	dated := func(cols []int, code bool) string {
		for _, c := range cols {
			if c < 0 || c >= len(r.Cells) {
				continue
			}
			if v := r.Cells[c]; c < len(r.Numbers) && r.Numbers[c] && dateValue.MatchString(v) || code && r.Width > 0 && dateCode.MatchString(v) {
				return v
			}
		}
		return ""
	}
	v := dated(codes, true)
	if v == "" {
		v = dated(texts, false)
	}
	if v == "" {
		return ""
	}
	return "The spreadsheet turned a name, code or size in this row into a date (" + v + "). In your original list, format that column as Text, type the value again and save the list as an Excel file (.xlsx). Then upload that. If " + v + " is right, the same steps keep it."
}

// vendorCodes are the columns of a Shopify or Square file that hold names,
// codes and options.
func vendorCodes(names []string) (codes []int) {
	for i, n := range names {
		if vendorCode.MatchString(strings.TrimSpace(n)) {
			codes = append(codes, i)
		}
	}
	return codes
}

// hiddenNote says that rows the owner can't see in Excel are read too.
func hiddenNote(t *importTable, body []sheetimport.Row) {
	var lines []string
	for _, r := range body {
		if r.Hidden {
			lines = append(lines, strconv.Itoa(r.Line))
		}
	}
	if len(lines) > 0 {
		t.notes = append(t.notes, fmt.Sprintf("%d %s hidden or filtered out in your spreadsheet, but %s read too: %s. Delete %s from the file if you don't want %s.",
			len(lines), plural(len(lines), "row is", "rows are"), plural(len(lines), "it is", "they are"), lineList(lines), plural(len(lines), "it", "them"), plural(len(lines), "it", "them")))
	}
}

var sizeName = regexp.MustCompile(`^(?:small|medium|large|regular|personal|family|extra large|x large|xl|half|full|glass|bottle|cup|bowl|single|double|sm|md|med|lg|\d+ ?(?:in|inch|oz))$`)

// sizeColumns says that a list has a column for each size and no price, or
// is "" when there are fewer than two.
func sizeColumns(names []string, body []sheetimport.Row) string {
	var found []string
	for i, n := range names {
		if n = inNote(n); sizeName.MatchString(sheetimport.NormalizeHeader(n)) && filledColumn(body, i) {
			found = append(found, n)
		}
	}
	if len(found) < 2 {
		return ""
	}
	return "Your list has a column for each size (" + strings.Join(found[:min(len(found), 5)], ", ") + "). Give each size its own row, with the columns Item, Size and Price, or choose one of them for Selling price."
}

var (
	// supplierOnly are headings of a list to order from, orderOnly those
	// about the order.
	supplierOnly = regexp.MustCompile(`^(?:srp|msrp|suggested .*|moq|min(?:imum)? order.*|wholesale.*)$`)
	orderOnly    = regexp.MustCompile(`^(?:moq|min(?:imum)? order.*)$`)
	// packSizes are the counts things are usually packed in. Fewer than a
	// dozen is as likely what is left on the shelf.
	packSizes = map[int]bool{12: true, 14: true, 15: true, 16: true, 18: true, 20: true, 21: true, 24: true, 25: true, 28: true, 30: true, 32: true, 35: true, 36: true, 40: true, 42: true, 45: true, 48: true, 50: true, 60: true, 64: true, 70: true, 72: true, 75: true, 80: true, 84: true, 90: true, 96: true, 100: true, 120: true, 144: true, 150: true, 200: true, 250: true, 288: true, 300: true, 400: true, 500: true, 1000: true}
)

// onlyPackSizes reports whether a column has nothing but usual pack sizes.
func onlyPackSizes(body []sheetimport.Row, col int) bool {
	found := false
	for _, r := range body {
		if col >= len(r.Cells) || r.Cells[col] == "" || isTotal(r.Cells) {
			continue
		}
		n, ok := wholeQuantity(r.Cells[col])
		if !ok || !packSizes[n] {
			return false
		}
		found = true
	}
	return found
}

// preferPriced leaves out a row without a price when another row of the
// same item has one. Toast's export has a row for each place an item gets a
// price from, in any order, and the first one would be added at 0.
func (t *importTable) preferPriced() {
	sku, name, price, variant := t.cols["sku"], t.cols["name"], t.cols["price"], t.cols["variant"]
	bySKU, byName := map[string]int{}, map[string]int{} // the first priced row
	id := func(rec []string) string { return strings.ToLower(rec[name] + "\n" + rec[variant]) }
	first := func(m map[string]int, k string, n int) {
		if _, seen := m[k]; !seen {
			m[k] = n
		}
	}
	for n, rec := range t.body {
		if v := strings.TrimSpace(rec[price]); t.skipped[n] != "" || v == "" || blankCell[strings.ToLower(v)] {
			continue
		}
		if rec[sku] != "" {
			first(bySKU, strings.ToLower(rec[sku]), n)
		}
		first(byName, id(rec), n)
	}
	for n, rec := range t.body {
		if v := strings.TrimSpace(rec[price]); t.skipped[n] != "" || v != "" && !blankCell[strings.ToLower(v)] {
			continue
		}
		at, found := bySKU[strings.ToLower(rec[sku])]
		if !found {
			// The same name with another number is another item.
			at, found = byName[id(rec)]
			found = found && (rec[sku] == "" || t.body[at][sku] == "")
		}
		if found {
			t.skipped[n] = fmt.Sprintf("This row has no price. Row %d is the same item with a price, so that one is read.", t.lines[at])
		}
	}
}

// packWeight is a quantity with a unit of weight or volume.
var packWeight = regexp.MustCompile(`(?i)^[\d.,]+ ?(?:lbs?|pounds?|oz|ounces?|kg|g|grams?|l|liters?|litres?|ml|gal|gallons?)\.?$`)

// stockProblem says why v isn't an opening stock, and what to do about it.
func stockProblem(v string) string {
	const must = "Opening stock must be a whole number, zero or more. "
	f, err := strconv.ParseFloat(ungroup(v), 64)
	if err == nil && !math.IsNaN(f) && f != math.Trunc(f) || packWeight.MatchString(v) {
		if err == nil {
			v = strconv.FormatFloat(f, 'f', -1, 64)
		}
		v, _ = cutRunes(v, 30)
		return must + "This row says " + v + ". Parts of a unit, such as weights, can't be kept yet: round it in your file, or leave it blank to start at 0 and count it later."
	}
	if v, cut := cutRunes(v, 30); !cut && !strings.Contains(v, "(unclear)") {
		return must + "This row says " + v + ". Write only a whole number, or leave it blank to start at 0."
	}
	return must + "Write only a whole number, or leave it blank to start at 0."
}
