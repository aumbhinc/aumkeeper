package domain

import (
	"errors"
	"math/rand"
	"testing"
)

// A fixed sale always comes to its own tax and total, and its lines add up to
// them, whatever the business charges now.
func TestFixedSalePrice(t *testing.T) {
	check := func(name string, f FixedSale, qty []int, rate float64) SaleTax {
		t.Helper()
		priced, totals, tax, err := f.Price(qty, rate)
		if err != nil {
			t.Errorf("%s: %v (%+v)", name, err, f)
			return tax
		}
		var net, taxed int64
		sold := make([]TaxedLine, len(priced))
		for i, p := range priced {
			if p.Sold.Net < 0 || p.Sold.TaxCents < 0 || !p.Sold.Taxed || (p.Sold.Kind != TaxTaxable && p.Sold.TaxCents != 0) {
				t.Errorf("%s: line %d: %+v", name, i, p.Sold)
			}
			if p.Net != f.Lines[i].Unit*int64(qty[i])-f.Lines[i].Discount {
				t.Errorf("%s: line %d is %d", name, i, p.Net)
			}
			net, taxed = net+p.Sold.Net, taxed+p.Sold.TaxCents
			sold[i] = p.Sold
			sold[i].Total = p.Net
		}
		if totals.Total != f.Total || totals.Tax != f.Tax || taxed != f.Tax || net != f.Total-f.Tax {
			t.Errorf("%s: total %d tax %d, lines net %d tax %d, want %d and %d", name, totals.Total, totals.Tax, net, taxed, f.Total, f.Tax)
		}
		// A refund of everything gives back exactly what was paid.
		if _, ok := ShareSale(sold, net, taxed, tax.Inclusive); !ok {
			t.Errorf("%s: can't be refunded", name)
		}
		return tax
	}
	two := []FixedLine{{Unit: 500, Discount: 100}, {Unit: 333}}
	if tax := check("no tax, in a business that charges some", FixedSale{Lines: two, Discount: 50, Total: 1183}, []int{2, 1}, 8.25); tax.Rate != 0 {
		t.Errorf("rate %v", tax.Rate)
	}
	if tax := check("the business's rate", FixedSale{Lines: two, Tax: 102, Total: 1335}, []int{2, 1}, 8.25); tax.Rate != 8.25 {
		t.Errorf("rate %v", tax.Rate)
	}
	check("another rate", FixedSale{Lines: two, Tax: 77, Total: 1310}, []int{2, 1}, 8.25)
	check("one line without tax", FixedSale{Lines: []FixedLine{{Unit: 1000, Exempt: true}, {Unit: 1000}}, Tax: 80, Total: 2080}, []int{1, 1}, 8.25)
	check("tax inside", FixedSale{Lines: two, Tax: 94, TaxInclusive: true, Total: 1233}, []int{2, 1}, 0)
	// Found in review: large orders whose tax fits no rate to three decimals.
	check("large, one line untaxed and not marked", FixedSale{Lines: []FixedLine{{Unit: 700001}, {Unit: 300007}}, Tax: 57750, Total: 1057758}, []int{1, 1}, 8.25)
	check("very large", FixedSale{Lines: []FixedLine{{Unit: 12345678}, {Unit: 7654321}, {Unit: 11}}, Tax: 1018519, Total: 21018529}, []int{1, 1, 1}, 8.25)
	check("a few cents of tax", FixedSale{Lines: []FixedLine{{Unit: 1000000}}, Tax: 4, Total: 1000004}, []int{1}, 8.25)
	check("a few cents of tax inside", FixedSale{Lines: []FixedLine{{Unit: 1000000}, {Unit: 1}}, Tax: 4, TaxInclusive: true, Total: 1000001}, []int{1, 1}, 8.25)
	check("free", FixedSale{Lines: []FixedLine{{Unit: 0}}}, []int{3}, 8.25)

	for name, f := range map[string]FixedSale{
		"doesn't add up":           {Lines: two, Total: 1234},
		"discount above the lines": {Lines: two, Discount: 2000, Total: 0},
		"tax on untaxed lines":     {Lines: []FixedLine{{Unit: 100, Exempt: true}}, Tax: 8, Total: 108},
		"tax above the price":      {Lines: []FixedLine{{Unit: 100}}, Tax: 300, Total: 400},
		"negative":                 {Lines: []FixedLine{{Unit: -100}}, Total: -100},
	} {
		if _, _, _, err := f.Price(make([]int, len(f.Lines)), 8.25); err == nil {
			t.Errorf("%s: no error for no quantity", name)
		}
		qty := []int{2, 1}[:len(f.Lines)]
		if len(qty) == 1 {
			qty = []int{1}
		}
		if _, _, _, err := f.Price(qty, 8.25); !errors.Is(err, ErrFixedPrice) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Shopify rounds the tax line by line, so it can be a few cents from any
	// one rate on the whole.
	r := rand.New(rand.NewSource(1756))
	for range 20000 {
		n := 1 + r.Intn(60)
		rate := int64(1 + r.Intn(20000)) // thousandths of a percent
		inclusive := r.Intn(3) == 0
		f, qty := FixedSale{TaxInclusive: inclusive}, make([]int, n)
		var sum int64
		for i := range n {
			qty[i] = 1 + r.Intn(12)
			l := FixedLine{Unit: int64(1 + r.Intn(5000)), Exempt: r.Intn(5) == 0}
			gross := l.Unit * int64(qty[i])
			if r.Intn(4) == 0 {
				l.Discount = r.Int63n(gross + 1)
			}
			net := gross - l.Discount
			sum += net
			if !l.Exempt {
				if inclusive {
					f.Tax += (net*rate*2 + 100000 + rate) / (2 * (100000 + rate))
				} else {
					f.Tax += (net*rate + 50000) / 100000
				}
			}
			f.Lines = append(f.Lines, l)
		}
		f.Total = sum
		if !inclusive {
			f.Total += f.Tax
		}
		if check("random", f, qty, 8.25); t.Failed() {
			t.FailNow()
		}
	}
}
