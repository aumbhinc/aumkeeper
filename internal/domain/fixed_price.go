package domain

import (
	"errors"
	"math"
)

// FixedSale is an order priced before it came here (#1756): a draft brought
// in from another system, at the prices the customer was given. Its amounts
// are used as they are; the catalog's prices and the business's tax rate are
// not. Only the confirmation of an imported draft sets it.
type FixedSale struct {
	// Lines are in the order's item order. Exempt lines had no tax.
	Lines []FixedLine
	// Discount is money off the whole order, Tax the whole tax and Total
	// what the customer was to pay, in cents.
	Discount, Tax, Total int64
	// TaxInclusive is whether Tax is already inside the prices.
	TaxInclusive bool
	// Source is noted on every line: "Shopify #D10".
	Source string
}

// FixedLine is a line's unit price and the money off the line, in cents.
type FixedLine struct {
	Unit, Discount int64
	Exempt         bool
}

// ErrFixedPrice means a fixed sale's own amounts don't fit together.
var ErrFixedPrice = errors.New("the order's amounts don't add up")

// Price works out a fixed sale's lines and totals. The totals are always its
// own. The rate shown is the business's rate when that gives the tax, or else
// the one that comes nearest; the lines then share the tax really charged,
// so every report and refund adds up to it.
func (f FixedSale) Price(quantities []int, businessRate float64) ([]PricedLine, SaleTotals, SaleTax, error) {
	fail := func() ([]PricedLine, SaleTotals, SaleTax, error) { return nil, SaleTotals{}, SaleTax{}, ErrFixedPrice }
	if len(quantities) != len(f.Lines) || len(f.Lines) == 0 || f.Discount < 0 || f.Tax < 0 {
		return fail()
	}
	lines := make([]PriceLine, len(f.Lines))
	var subtotal, taxable int64
	for i, l := range f.Lines {
		if quantities[i] <= 0 || l.Unit < 0 || l.Discount < 0 || l.Discount > l.Unit*int64(quantities[i]) {
			return fail()
		}
		lines[i] = PriceLine{UnitCents: l.Unit, Quantity: quantities[i], Discount: Discount{Amount: Dollars(l.Discount)}}
		if l.Exempt && f.Tax > 0 {
			lines[i].Tax = &LineTax{Kind: TaxExempt}
		} else {
			taxable += l.Unit*int64(quantities[i]) - l.Discount
		}
		subtotal += l.Unit*int64(quantities[i]) - l.Discount
	}
	want := subtotal - f.Discount
	if !f.TaxInclusive {
		want += f.Tax
	}
	if f.Discount > subtotal || want != f.Total {
		return fail()
	}
	off := Discount{Amount: Dollars(f.Discount)}
	tax := SaleTax{Inclusive: f.TaxInclusive && f.Tax > 0}
	if f.Tax == 0 {
		priced, totals, err := PriceSale(lines, off, tax)
		if err != nil {
			return nil, SaleTotals{}, SaleTax{}, err
		}
		return priced, totals, tax, nil
	}
	if taxable <= 0 {
		return fail() // tax on lines that all say they had none
	}

	// The taxed lines' share of the sale once the order discount is off.
	base := float64(taxable) * float64(subtotal-f.Discount) / float64(subtotal)
	if tax.Inclusive {
		base -= float64(f.Tax)
	}
	if base <= 0 {
		return fail()
	}
	near := max(math.Round(float64(f.Tax)/base*100*1000)/1000, 0.001)
	if near > 100 {
		return fail()
	}
	var priced []PricedLine
	var totals SaleTotals
	for _, rate := range []float64{businessRate, near} {
		if rate <= 0 {
			continue
		}
		tax.Rate = rate
		var err error
		if priced, totals, err = PriceSale(lines, off, tax); err != nil {
			return nil, SaleTotals{}, SaleTax{}, err
		}
		if totals.Tax == f.Tax {
			return priced, totals, tax, nil
		}
	}

	// No one rate gives this tax, because it was rounded line by line or some
	// lines weren't taxed. It is shared among the taxed lines by their price.
	var whole, before int64
	for _, p := range priced {
		if p.Sold.Kind == TaxTaxable {
			whole += p.Sold.Net
			if tax.Inclusive {
				whole += p.Sold.TaxCents
			}
		}
	}
	for i := range priced {
		s := &priced[i].Sold
		if s.Kind != TaxTaxable {
			continue
		}
		part := s.Net
		if tax.Inclusive {
			part += s.TaxCents
		}
		s.TaxCents = AllocateCents(f.Tax, before+part, whole) - AllocateCents(f.Tax, before, whole)
		if tax.Inclusive {
			s.Net = part - s.TaxCents
		}
		before += part
	}
	if whole <= 0 {
		return fail()
	}
	totals.Tax = f.Tax
	totals.Total = f.Total
	return priced, totals, tax, nil
}
