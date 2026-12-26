package assistant

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"aumkeeper/internal/domain"
)

// Matching supplier invoice lines to the catalog (#572). This is the
// read-only half of a restock: it says which product each line is, how
// many single units would arrive, and what the new cost does to the
// margin. Nothing here receives stock or changes a cost.

// How a line was matched.
const (
	InvoiceMatched   = "matched"   // exactly one product
	InvoiceAmbiguous = "ambiguous" // several products fit; Choices lists them
	InvoiceUnmatched = "unmatched" // no product fits
)

// Flags on a matched line.
const (
	FlagMarginDrop = "margin_drop" // the margin is lower at the invoice's cost
	FlagBelowCost  = "below_cost"  // the invoice's cost is at or above the retail price
	FlagNoPrice    = "no_price"    // the product has no retail price, so no margin
)

// maxCaseUnits caps how many single units one case may hold.
const maxCaseUnits = 10000

// minCodeRunes is the shortest SKU or barcode looked for inside a
// description, so a quantity like "12" is never read as a product code.
const minCodeRunes = 3

// InvoiceMatch is the product a line was matched to, with the cost and
// margin before and after. Money is in dollars per single unit; the unit
// cost keeps four decimals, as stock receipts do. A margin is nil when it
// cannot be stated: no cost on file, or no retail price.
type InvoiceMatch struct {
	ProductID int    `json:"product_id"`
	Name      string `json:"name"`
	SKU       string `json:"sku,omitempty"`
	// Pack is the product's own pack of UnitsPerCase units, when it has one.
	Pack string `json:"pack,omitempty"`
	// Units is how many single units the line adds: quantity × units per case.
	Units       int      `json:"units"`
	Price       float64  `json:"price"`
	OldUnitCost *float64 `json:"old_unit_cost,omitempty"`
	NewUnitCost float64  `json:"new_unit_cost"`
	OldMargin   *float64 `json:"old_margin,omitempty"` // percent
	NewMargin   *float64 `json:"new_margin,omitempty"` // percent
	Flags       []string `json:"flags,omitempty"`
}

// InvoiceChoice is one product an ambiguous line could be.
type InvoiceChoice struct {
	ProductID int    `json:"product_id"`
	Name      string `json:"name"`
	SKU       string `json:"sku,omitempty"`
}

// matchInvoiceLines fills in each line's Status, Match or Choices and
// Check, and the draft's counts, from one workspace's products.
func matchInvoiceLines(draft *InvoiceDraft, products []domain.Product) {
	draft.Unresolved, draft.MarginDrops = 0, 0
	for i := range draft.Lines {
		l := &draft.Lines[i]
		l.Match, l.Choices, l.Check = nil, nil, ""
		found := matchInvoiceProducts(products, l.Description)
		switch len(found) {
		case 0:
			l.Status = InvoiceUnmatched
			l.Check = "No product in your catalog matches this line. Add the product, or name it as it is in your catalog."
			draft.Unresolved++
		case 1:
			l.Status = InvoiceMatched
			l.Match = invoiceMatch(found[0], *l)
			if l.UnitsPerCase == 0 && slices.Contains(l.Match.Flags, FlagBelowCost) {
				packed := *l
				packed.UnitsPerCase = packPrinted(found[0], l.Description)
				if m := invoiceMatch(found[0], packed); !slices.Contains(m.Flags, FlagBelowCost) {
					l.UnitsPerCase, l.Match = packed.UnitsPerCase, m
				}
			}
			l.Check = matchCheck(*l.Match)
			if slices.Contains(l.Match.Flags, FlagMarginDrop) {
				draft.MarginDrops++
			}
		default:
			l.Status = InvoiceAmbiguous
			for j, p := range found {
				if j == maxChoices {
					break
				}
				l.Choices = append(l.Choices, InvoiceChoice{ProductID: p.ID, Name: p.Name, SKU: p.SKU})
			}
			l.Check = "Which product is this? " + choices(found)
			draft.Unresolved++
		}
	}
}

// matchInvoiceProducts finds the active products a printed description
// refers to. A SKU or barcode printed on the line wins (the product's own
// or one of its packs'); then products whose name has every word of the description as a whole
// word (never a fragment of one); then products
// whose whole name appears in the description, since suppliers print more
// than the name ("Green Tea 100ct box"). Several results mean the line is
// ambiguous: the caller asks, it never picks.
func matchInvoiceProducts(products []domain.Product, desc string) []domain.Product {
	has := printedCodes(desc)
	var byCode []domain.Product
	for _, p := range products {
		if p.Status != domain.ProductStatusActive {
			continue
		}
		hit := has(p.SKU) || slices.ContainsFunc(p.Barcodes, has)
		for _, pk := range p.Packs {
			hit = hit || has(pk.SKU) || slices.ContainsFunc(pk.Barcodes, has)
		}
		if hit {
			byCode = append(byCode, p)
		}
	}
	if len(byCode) > 0 {
		return byCode
	}
	words := nameWords(desc)
	if m := wholeWordMatches(products, words); len(m) > 0 {
		return m
	}
	var byName []domain.Product
	for _, p := range products {
		if p.Status != domain.ProductStatusActive {
			continue
		}
		name := nameWords(p.Name)
		if len(name) > 0 && !slices.ContainsFunc(name, func(w string) bool { return !slices.Contains(words, w) }) {
			byName = append(byName, p)
		}
	}
	return byName
}

// packPrinted is how many units the one pack of p holds whose SKU or barcode
// is printed on the line, or 0 when none is, several are, or the product's
// own code is there too. A code alone does not say the line counts packs, so
// it is used only for a cost no single unit could have.
func packPrinted(p domain.Product, desc string) int {
	has := printedCodes(desc)
	if has(p.SKU) || slices.ContainsFunc(p.Barcodes, has) {
		return 0
	}
	units := 0
	for _, pk := range p.Packs {
		if !has(pk.SKU) && !slices.ContainsFunc(pk.Barcodes, has) {
			continue
		}
		if units != 0 {
			return 0
		}
		units = pk.Units
	}
	return units
}

// printedCodes reports whether a SKU or barcode is printed in a description.
func printedCodes(desc string) func(code string) bool {
	var codes []string
	for _, f := range strings.Fields(normalize(desc)) {
		f = strings.TrimFunc(f, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		if len([]rune(f)) >= minCodeRunes {
			codes = append(codes, f)
		}
	}
	return func(code string) bool {
		code = normalize(code)
		return code != "" && slices.Contains(codes, code)
	}
}

// wholeWordMatches finds the active products whose name contains every
// word of the description as a whole word, never as part of a longer one
// ("tea" is not in "Steak Sauce"). A product whose name is exactly the
// description's words wins over longer names, as for a sale.
func wholeWordMatches(products []domain.Product, words []string) []domain.Product {
	if len(words) == 0 {
		return nil
	}
	var exact, partial []domain.Product
	for _, p := range products {
		if p.Status != domain.ProductStatusActive {
			continue
		}
		name := nameWords(p.Name)
		if slices.ContainsFunc(words, func(w string) bool { return !slices.Contains(name, w) }) {
			continue
		}
		if slices.Equal(name, words) {
			exact = append(exact, p)
		} else {
			partial = append(partial, p)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return partial
}

// nameWords splits text into lower-case words of letters and digits.
func nameWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// invoiceMatch works out units, unit cost and margins for a line matched
// to p. Prices and case costs are in whole cents; unit costs are compared
// in ten-thousandths of a dollar, the precision stock receipts keep. The
// model's figures are only the line's quantity, case size and printed cost.
func invoiceMatch(p domain.Product, l InvoiceLine) *InvoiceMatch {
	per := max(l.UnitsPerCase, 1)
	m := &InvoiceMatch{ProductID: p.ID, Name: p.Name, SKU: p.SKU, Units: l.Quantity * per, Price: math.Round(p.Price*100) / 100}
	if per > 1 {
		for _, pk := range p.Packs {
			if pk.Active && pk.Units == per {
				m.Pack = pk.Name
				break
			}
		}
	}
	caseCents := domain.Cents(l.UnitCost) // one counted item: a case, or a unit
	price := domain.Cents(p.Price)
	// Both unit costs in ten-thousandths of a dollar, so an unchanged cost
	// compares equal however many fractional cents it has.
	oldTenK := int64(math.Round(p.Cost * 1e4))
	newTenK := int64(math.Round(float64(caseCents) * 100 / float64(per)))
	m.NewUnitCost = float64(newTenK) / 1e4
	if oldTenK > 0 {
		c := float64(oldTenK) / 1e4
		m.OldUnitCost = &c
	}
	if price <= 0 {
		m.Flags = append(m.Flags, FlagNoPrice)
		return m
	}
	// The new margin compares one case's retail value with its cost, so a
	// case price that does not divide evenly loses nothing to rounding.
	retail := float64(price) * float64(per)
	after := percent((retail - float64(caseCents)) / retail)
	m.NewMargin = &after
	if oldTenK > 0 {
		priceTenK := float64(price) * 100
		before := percent((priceTenK - float64(oldTenK)) / priceTenK)
		m.OldMargin = &before
		// Only a higher unit cost can be a margin drop.
		if newTenK > oldTenK && after < before {
			m.Flags = append(m.Flags, FlagMarginDrop)
		}
	}
	if float64(caseCents) >= retail {
		m.Flags = append(m.Flags, FlagBelowCost)
	}
	return m
}

// percent rounds a ratio to a percentage with one decimal.
func percent(ratio float64) float64 { return math.Round(ratio*1000) / 10 }

// matchCheck is the sentence shown for a matched line that needs a look,
// or "" when nothing does.
func matchCheck(m InvoiceMatch) string {
	price := fmt.Sprintf("$%.2f", m.Price)
	switch {
	case slices.Contains(m.Flags, FlagNoPrice):
		return m.Name + " has no retail price, so there is no margin to show."
	case slices.Contains(m.Flags, FlagBelowCost):
		return fmt.Sprintf("This cost is at or above the %s retail price of %s.", price, m.Name)
	case slices.Contains(m.Flags, FlagMarginDrop):
		return fmt.Sprintf("Margin drops from %s to %s at the %s retail price.", percentText(*m.OldMargin), percentText(*m.NewMargin), price)
	}
	return ""
}

// percentText writes a percentage without a trailing ".0".
func percentText(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64) + "%"
}
