package assistant

import (
	"slices"

	"aumkeeper/internal/domain"
)

// SupplierLine is one line of a supplier's invoice file (#1760): the codes in
// its code columns, the item's name, and its figures as the file has them.
type SupplierLine struct {
	Codes        []string
	Name         string
	Quantity     int
	UnitsPerCase int   // 0 or 1 for single units
	CostCents    int64 // of one case, or of one unit
}

// SupplierMatch is what a line was matched to. Exactly one product is a
// match, several are for the owner to choose from.
type SupplierMatch struct {
	Products []domain.Product
	// Pack is the product's pack the line's code belongs to, nil when it is
	// the product's own code or the line was matched by name. Its size is
	// never the line's: only the invoice says how many are in a case.
	Pack *domain.Pack
	// BelowCost says the line's cost is at or above the selling price, as
	// when a case is read as one unit.
	BelowCost bool
}

// MatchSupplierLine finds a line's product among one business's products, as
// matchInvoiceLines does for an invoice Aum reads. A file has its codes in
// columns of their own, so it is stricter: only those are looked up as codes,
// and a name has to be the product's whole name.
func MatchSupplierLine(products []domain.Product, l SupplierLine) SupplierMatch {
	var codes []string
	for _, c := range l.Codes {
		if c = normalize(c); len([]rune(c)) >= minCodeRunes {
			codes = append(codes, c)
		}
	}
	var m SupplierMatch
	for _, h := range productsWithCode(products, func(code string) bool { return slices.Contains(codes, normalize(code)) }) {
		m.Products, m.Pack = append(m.Products, h.product), h.pack
	}
	if words := nameWords(l.Name); len(m.Products) == 0 && len(words) > 0 {
		for _, p := range wholeWordMatches(products, words) {
			if slices.Equal(nameWords(p.Name), words) {
				m.Products = append(m.Products, p)
			}
		}
	}
	if len(m.Products) != 1 {
		m.Pack = nil
		return m
	}
	line := InvoiceLine{Quantity: l.Quantity, UnitCost: float64(l.CostCents) / 100, UnitsPerCase: l.UnitsPerCase}
	m.BelowCost = slices.Contains(invoiceMatch(m.Products[0], line).Flags, FlagBelowCost)
	return m
}
