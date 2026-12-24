package services

import (
	"fmt"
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
	// ownStock is the stock of a named store in a Lightspeed list.
	ownStock      = regexp.MustCompile(`(?i)^inventory_.+|.+ (?:quantity|qty)[ _]on[ _]hand$`)
	lightspeedRow = regexp.MustCompile(`(?i)^(?:supply_price|retail_price)$`)
	// dateValue is a date Excel stored for what was typed as "3-4", and
	// dateCode how it writes that in a CSV file.
	dateValue = regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)
	dateCode  = regexp.MustCompile(`^(?:\d{1,2}-(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)|(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)-\d\d)$`)
)

func filledColumn(body []sheetimport.Row, c int) bool {
	return slices.ContainsFunc(body, func(r sheetimport.Row) bool { return c < len(r.Cells) && r.Cells[c] != "" })
}

// settleColumns corrects the recognised columns from what else the list has,
// and says so.
func settleColumns(cols map[string]int, names []string, body []sheetimport.Row) (notes []string) {
	keys := make([]string, len(names))
	for i, n := range names {
		keys[i] = sheetimport.NormalizeHeader(n)
	}
	// Clover calls the UPC a product code, next to the SKU.
	if _, has := cols["barcode"]; !has {
		if c := slices.Index(keys, "product code"); c >= 0 && c != cols["sku"] && slices.Contains(keys, "sku") && mostlyDigits(body, c) {
			cols["barcode"] = c
		}
	}
	if _, has := cols["stock"]; !has {
		lightspeed := slices.ContainsFunc(names, lightspeedRow.MatchString)
		var places []int
		for i, n := range names {
			if ownStock.MatchString(n) && !aboutMany(n, false) && filledColumn(body, i) && (lightspeed || !strings.HasPrefix(strings.ToLower(n), "inventory_")) {
				places = append(places, i)
			}
		}
		if len(places) == 1 {
			cols["stock"] = places[0]
		} else if len(places) > 1 {
			var of []string
			for _, c := range places[:min(len(places), 5)] {
				of = append(of, names[c])
			}
			notes = append(notes, "Your list has stock for several locations ("+strings.Join(of, ", ")+"), so none is imported and every product starts at 0. Choose one of them for Stock on hand below, or count the stock later.")
		}
	}

	packs := slices.IndexFunc(names, func(n string) bool { return aboutMany(n, true) })
	price, priced := cols["price"]
	cost, costed := cols["cost"]
	if priced && !costed && plainPrice.MatchString(keys[price]) {
		if s := slices.IndexFunc(keys, suggestedPrice.MatchString); s >= 0 && s != price && filledColumn(body, s) {
			if packs >= 0 {
				// A supplier's list: the plain price is what the owner pays.
				cols["price"] = s
				if oneUnit.MatchString(names[price]) {
					cols["cost"] = price
					notes = append(notes, fmt.Sprintf("This looks like a supplier's price list, so Selling price is read from %s and Cost from %s. Change them below if that is wrong.", names[s], names[price]))
				} else {
					notes = append(notes, fmt.Sprintf("This looks like a supplier's price list, so Selling price is read from %s. %s is not used, because it could be for a whole case. If it is what you pay for one unit, choose it for Cost.", names[s], names[price]))
				}
			} else {
				notes = append(notes, fmt.Sprintf("Your list has both %s and %s. Selling price is read from %s. If that is what you pay, change it below.", names[price], names[s], names[price]))
			}
			return notes
		}
	}
	if packs >= 0 {
		var unsure []string
		for _, c := range []struct {
			col int
			has bool
		}{{price, priced}, {cost, costed}} {
			if c.has && !oneUnit.MatchString(names[c.col]) {
				unsure = append(unsure, names[c.col])
			}
		}
		if len(unsure) > 0 {
			notes = append(notes, fmt.Sprintf("Your list has a column about cases or packs (%s). %s must be for one unit, not a whole case. Check the amounts below.", names[packs], strings.Join(unsure, " and ")))
		}
	}
	return notes
}

// optionsOf are the columns, such as Size, that tell products with the same
// name apart, when the list has such products.
func optionsOf(names []string, body []sheetimport.Row, name int) (options []int) {
	for i, n := range names {
		if i != name && optionColumns.MatchString(sheetimport.NormalizeHeader(n)) && filledColumn(body, i) {
			options = append(options, i)
		}
	}
	if len(options) == 0 {
		return nil
	}
	first := map[string]string{}
	for _, r := range body {
		if name >= len(r.Cells) || r.Cells[name] == "" {
			continue
		}
		key, option := strings.ToLower(r.Cells[name]), strings.ToLower(optionText(r, options))
		if was, seen := first[key]; seen && was != option {
			return options
		} else if !seen {
			first[key] = option
		}
	}
	return nil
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

// madeADate reports a code or name that the spreadsheet turned into a date.
func madeADate(r sheetimport.Row, c int, code bool) bool {
	if c < 0 || c >= len(r.Cells) {
		return false
	}
	return c < len(r.Numbers) && r.Numbers[c] && dateValue.MatchString(r.Cells[c]) || code && dateCode.MatchString(r.Cells[c])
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

// sizeColumns names the columns of a menu that has a price for each size,
// or "" when there are fewer than two.
func sizeColumns(names []string, body []sheetimport.Row) string {
	var found []string
	for i, n := range names {
		if sizeName.MatchString(sheetimport.NormalizeHeader(n)) && filledColumn(body, i) {
			found = append(found, n)
		}
	}
	if len(found) < 2 {
		return ""
	}
	return strings.Join(found[:min(len(found), 5)], ", ")
}
