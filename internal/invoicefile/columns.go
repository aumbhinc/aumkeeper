package invoicefile

import (
	"regexp"
	"slices"
	"strings"

	"aumkeeper/internal/sheetimport"
)

// field is what a column of an invoice holds.
type field int

const (
	unused field = iota
	code
	name
	quantity
	ordered     // what was ordered, which is not what arrived
	backOrdered // what is still to come
	adjusted    // a discount or deposit, which changes what the item cost
	measured
	caseSize
	cost
	total
	net // the line total after any discount
)

// measure is what a quantity counts, or what a cost is the cost of, as far
// as the file says so.
type measure int

const (
	unsaid  measure = iota
	single          // single units
	byCase          // cases
	unclear         // something else, such as a dozen, or two things at once
)

func (m measure) and(other measure) measure {
	switch {
	case m == unsaid || m == other:
		return other
	case other == unsaid:
		return m
	}
	return unclear
}

// heading is what a column heading says. Of two columns for one thing the
// lower rank is used, and equals are a question for the owner.
type heading struct {
	field field
	rank  int
	per   measure
}

// headings are the ones recognised, as sheetimport.NormalizeHeader writes them.
var headings = func() map[string]heading {
	out := map[string]heading{}
	for _, h := range []struct {
		heading
		names string
	}{
		{heading{field: code}, "barcode|bar code|barcode number|item barcode|product barcode|upc|upc code|upc number|upc ean|ean|ean code|ean13|ean 13|gtin|sku|sku number|sku code|item number|item no|item num|item code|item id|item sku|product code|product number|product no|product id|product sku|stock code|code|vendor item number|supplier item number|supplier code|catalog number"},
		{heading{field: name}, "product name|item name|item description|product description|description|desc|name|particulars|product|title|item"},
		{heading{field: quantity}, "shipped|qty shipped|quantity shipped|shipped qty|shipped quantity|ship qty|delivered|qty delivered|quantity delivered|delivered qty|received|qty received|quantity received"},
		{heading{field: quantity, per: single}, "units shipped|shipped units|units delivered|units received"},
		{heading{field: quantity, per: byCase}, "cases shipped|shipped cases|cases delivered|cases received"},
		{heading{field: quantity, rank: 1}, "qty|quantity|qty invoiced|quantity invoiced|invoiced qty|invoice qty|billed qty|qty billed"},
		{heading{field: quantity, rank: 1, per: single}, "units|pieces|pcs|number of units|qty units|units qty|total units"},
		{heading{field: quantity, rank: 1, per: byCase}, "cases|number of cases|qty cases|cases qty"},
		{heading{field: ordered}, "ordered|qty ordered|quantity ordered|ordered qty|ordered quantity|order qty|order quantity|units ordered|cases ordered"},
		{heading{field: backOrdered}, "back ordered|backordered|back order|backorder|b o|bo|qty bo|bo qty|qty back ordered|qty backordered|quantity back ordered|quantity backordered|back ordered qty|backordered qty|back order qty|backorder qty|qty b o|b o qty"},
		{heading{field: adjusted}, "discount|disc|discount amount|discount amt|disc amount|disc amt|discount percent|disc percent|discount rate|line discount|trade discount|scheme|cash disc|less|unit discount|case discount|deposit|deposits|bottle deposit|container deposit|deposit amount|crv|allowance|allowances|off invoice|promotion|promotions|promo|promotional allowance|rebate"},
		{heading{field: measured}, "uom|u m|um|unit of measure|unit"},
		{heading{field: caseSize}, "pack|pack size|packsize|pack qty|pack quantity|case size|case pack|casepack|case qty|case quantity|case count|units per case|units case|units in case|units in a case|units per pack|per case|qty per case|quantity per case|items per case|pieces per case|pcs per case"},
		{heading{field: cost}, "cost|price|rate|net cost|net price|your cost|your price|wholesale cost|wholesale price|invoice cost|invoice price"},
		{heading{field: cost, per: single}, "unit cost|unit price|cost each|price each|each cost|each price|cost per unit|price per unit|cost unit|price unit|net unit cost|net unit price|unit net|cost of one unit"},
		{heading{field: cost, per: byCase}, "case cost|case price|cost per case|price per case|cost case|price case|net case cost|net case price|case net|cost of one case"},
		{heading{field: total}, "total|line total|amount|line amount|amt|total amount|extended|extended amount|extended cost|extended price|extended total|extension|ext|ext amount|ext amt|ext cost|ext price|ext total|total cost|total price|subtotal|sub total"},
		// "Net" is mostly the line's net amount, and never surely the cost of one.
		{heading{field: net}, "net|net amount|net total|net line total"},
	} {
		for i, n := range strings.Split(h.names, "|") {
			x := h.heading
			if x.field == name {
				x.rank = i // the surest first
			}
			out[n] = x
		}
	}
	return out
}()

var (
	caseWord = regexp.MustCompile(`(?i)\b(?:cases?|cs|cartons?|ctn)\b`)
	unitWord = regexp.MustCompile(`(?i)\b(?:each|ea|units?|pieces?|pcs?|singles?)\b`)
	currency = regexp.MustCompile(` (?:usd|npr|rs)$`)
	note     = regexp.MustCompile(`[(\[][^)\]]*`)
	number   = regexp.MustCompile(`\d`)
)

// headingOf reads one heading. NormalizeHeader leaves out a note in brackets,
// but "Cost (per case)" and "Qty (units)" say there what they are about.
func headingOf(text string) heading {
	h := headings[currency.ReplaceAllString(sheetimport.NormalizeHeader(text), "")]
	if h.field != quantity && h.field != cost {
		return h
	}
	for _, n := range note.FindAllString(text, -1) {
		inCases, inUnits := caseWord.MatchString(n), unitWord.MatchString(n)
		switch {
		case inCases && inUnits, h.field == cost && number.MatchString(n):
			h.per = unclear // "Cost (case of 12 units)", "Price (per 12)"
		case inCases:
			h.per = h.per.and(byCase)
		case inUnits:
			h.per = h.per.and(single)
		}
	}
	return h
}

// uomOf is what a unit of measure such as "CS" or "EA" counts. Boxes and
// packs hold several units without saying how many, as cases do. known is
// false for a word not in these lists, such as "CT", which is a carton to
// some suppliers and a count to others.
func uomOf(text string) (m measure, known bool) {
	switch strings.Trim(strings.ToLower(text), " .") {
	case "":
		return unsaid, true
	case "cs", "ca", "c/s", "case", "cases", "ctn", "carton", "cartons", "bx", "box", "boxes", "pk", "pack", "packs":
		return byCase, true
	case "ea", "each", "unit", "units", "pc", "pcs", "piece", "pieces", "single", "singles":
		return single, true
	case "dz", "doz", "dozen", "gr", "gross", "plt", "pallet", "pallets":
		return unclear, true
	}
	return unclear, false
}

// table is where an invoice's lines stand in a sheet.
type table struct {
	rows   []sheetimport.Row
	header int
	heads  []heading // by column
}

// headerRows is how far down the headings are looked for: a supplier's name,
// address and terms can take many rows above them.
const headerRows = 60

// find looks for the row of headings: the one with the most recognised, at
// least two and one of them the item's code or description. found is 0 when
// there is none.
func find(rows []sheetimport.Row) (t table, found int) {
	for i, r := range rows[:min(len(rows), headerRows)] {
		heads, seen := make([]heading, len(r.Cells)), map[field]bool{}
		for c, text := range r.Cells {
			if heads[c] = headingOf(text); heads[c].field != unused {
				seen[heads[c].field] = true
			}
		}
		if len(seen) > found && len(seen) > 1 && (seen[code] || seen[name]) {
			t, found = table{rows: rows, header: i, heads: heads}, len(seen)
		}
	}
	return t, found
}

// has reports a heading for f.
func (t table) has(f field) bool {
	return slices.ContainsFunc(t.heads, func(h heading) bool { return h.field == f })
}

func (t table) title(c int) string { return t.rows[t.header].Cells[c] }

// columns are the columns for f: those of the lowest rank, without the ones
// that hold nothing when another does.
func (t table) columns(f field) []int {
	best := 1 << 30
	for _, h := range t.heads {
		if h.field == f {
			best = min(best, h.rank)
		}
	}
	var all, filled []int
	for c, h := range t.heads {
		if h.field != f || h.rank > best {
			continue
		}
		all = append(all, c)
		if slices.ContainsFunc(t.rows[t.header+1:], func(r sheetimport.Row) bool { return cell(r, c) != "" }) {
			filled = append(filled, c)
		}
	}
	if len(filled) > 0 {
		return filled
	}
	return all[:min(len(all), 1)]
}

func cell(r sheetimport.Row, c int) string {
	if c < 0 || c >= len(r.Cells) {
		return ""
	}
	return strings.Join(strings.Fields(r.Cells[c]), " ")
}
