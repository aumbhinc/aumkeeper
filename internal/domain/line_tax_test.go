package domain

import (
	"math/big"
	"math/rand"
	"slices"
	"testing"
)

// frozenPrice is PriceSale's arithmetic as it was before products had their
// own tax (#1535), kept here so a business without categories can be held to
// it to the cent.
func frozenPrice(lines []PriceLine, orderDiscount Discount, tax SaleTax) SaleTotals {
	var t SaleTotals
	for _, l := range lines {
		gross := l.UnitCents * int64(l.Quantity)
		t.ItemsGross += gross
		t.ItemDiscounts += l.Discount.off(gross)
	}
	t.Subtotal = t.ItemsGross - t.ItemDiscounts
	t.OrderDiscount = orderDiscount.off(t.Subtotal)
	t.Total = t.Subtotal - t.OrderDiscount
	if tax.Exempt {
		if tax.Inclusive && tax.NoTaxReduces {
			t.TaxRemoved = tax.On(t.Total)
			t.Total -= t.TaxRemoved
		}
		return t
	}
	t.Tax = tax.On(t.Total)
	if !tax.Inclusive {
		t.Total += t.Tax
	}
	return t
}

// frozenRefund is what units before..after of line i gave back before lines
// kept their own tax (repository.saleShares and ReverseSale at #1339).
func frozenRefund(totals []int64, i int, net, tax int64, inclusive bool, before, after, qty int64) (int64, int64) {
	alloc := func(amount, n, d int64) int64 {
		if d == 0 {
			return 0
		}
		v := new(big.Int).Mul(big.NewInt(amount), big.NewInt(n))
		return v.Quo(v, big.NewInt(d)).Int64()
	}
	var start, subtotal int64
	for j, v := range totals {
		if j < i {
			start += v
		}
		subtotal += v
	}
	end := start + totals[i]
	base, inside := net, int64(0)
	if inclusive {
		base, inside = net+tax, tax
	}
	from, to := alloc(base, start, subtotal), alloc(base, end, subtotal)
	from, to = from+alloc(to-from, before, qty), from+alloc(to-from, after, qty)
	in := alloc(inside, to, base) - alloc(inside, from, base)
	if inclusive {
		return to - from - in, in
	}
	share := alloc(tax, end, subtotal) - alloc(tax, start, subtotal)
	return to - from, alloc(share, after, qty) - alloc(share, before, qty)
}

func randomLines(r *rand.Rand, taxes []*LineTax) []PriceLine {
	lines := make([]PriceLine, 1+r.Intn(8))
	for j := range lines {
		lines[j] = PriceLine{UnitCents: r.Int63n([]int64{3, 200, 20_000, 5_000_000}[r.Intn(4)]), Quantity: 1 + r.Intn(30), Tax: taxes[r.Intn(len(taxes))]}
		switch r.Intn(4) {
		case 0:
			lines[j].Discount = Discount{Percent: float64(r.Intn(100001)) / 1000}
		case 1:
			lines[j].Discount = Discount{Amount: Dollars(r.Int63n(lines[j].UnitCents + 1))}
		}
	}
	return lines
}

func randomOrderDiscount(r *rand.Rand, lines []PriceLine) Discount {
	switch r.Intn(3) {
	case 0:
		return Discount{Percent: float64(r.Intn(100001)) / 1000}
	case 1:
		return Discount{Amount: Dollars(r.Int63n(frozenPrice(lines, Discount{}, SaleTax{}).Subtotal + 1))}
	}
	return Discount{}
}

func soldLines(priced []PricedLine) ([]TaxedLine, []int64) {
	var sold []TaxedLine
	var totals []int64
	for _, p := range priced {
		sold, totals = append(sold, p.Sold), append(totals, p.Net)
	}
	return sold, totals
}

// With no categories, or with every product at the same rate, a sale costs,
// records and refunds exactly what it did before.
func TestOneRateIsUnchanged(t *testing.T) {
	r := rand.New(rand.NewSource(1536))
	for i := range 60000 {
		rate := float64(r.Intn(30001)) / 1000
		tax := SaleTax{Rate: rate, Inclusive: r.Intn(2) == 0, NoTaxReduces: r.Intn(2) == 0, Exempt: r.Intn(5) == 0}
		taxes := []*LineTax{nil}
		if r.Intn(2) == 0 && rate > 0 {
			taxes = append(taxes, &LineTax{Category: "Same", Kind: TaxTaxable, Rate: rate})
		}
		lines := randomLines(r, taxes)
		disc := randomOrderDiscount(r, lines)
		priced, got, err := PriceSale(lines, disc, tax)
		if err != nil {
			t.Fatal(err)
		}
		if want := frozenPrice(lines, disc, tax); got != want {
			t.Fatalf("case %d: %+v, was %+v", i, got, want)
		}
		sold, totals := soldLines(priced)
		net := got.Total - got.Tax
		kept, ok := ShareSale(sold, net, got.Tax, tax.Inclusive)
		if !ok {
			t.Fatalf("case %d: lines don't add up to the sale", i)
		}
		for j := range sold { // as the previous release stores them
			sold[j] = TaxedLine{Total: sold[j].Total}
		}
		old, ok := ShareSale(sold, net, got.Tax, tax.Inclusive)
		if !ok && got.Subtotal > 0 {
			t.Fatalf("case %d: an old sale's lines don't add up", i)
		}
		for j, l := range lines {
			qty := int64(l.Quantity)
			before := r.Int63n(qty)
			after := before + 1 + r.Int63n(qty-before)
			wantNet, wantTax := frozenRefund(totals, j, net, got.Tax, tax.Inclusive, before, after, qty)
			for name, s := range map[string]LineShare{"kept": kept[j], "old": old[j]} {
				if n, x := s.Units(before, after, qty); n != wantNet || x != wantTax {
					t.Fatalf("case %d line %d (%s) units %d–%d: %d + %d, was %d + %d", i, j, name, before, after, n, x, wantNet, wantTax)
				}
			}
		}
	}
}

// A mixed sale held to exact fractions: each rate's share of the discount is
// within a cent of the exact one, its tax is that share's tax rounded half
// up, everything adds up to the total, and partial refunds in any steps give
// back each line exactly.
func TestMixedRatesAgainstExactMath(t *testing.T) {
	r := rand.New(rand.NewSource(15360))
	for i := range 30000 {
		std := []float64{0, 13, 8.25, float64(r.Intn(30001)) / 1000}[r.Intn(4)]
		tax := SaleTax{Rate: std, Inclusive: r.Intn(2) == 0, NoTaxReduces: r.Intn(2) == 0, Exempt: r.Intn(6) == 0}
		reduced := 0.001 + float64(r.Intn(30000))/1000
		taxes := []*LineTax{nil, {"Reduced", TaxTaxable, reduced}, {"Zero", TaxZeroRated, 0}, {"Exempt", TaxExempt, 0}}
		lines := randomLines(r, taxes)
		disc := randomOrderDiscount(r, lines)
		priced, tot, err := PriceSale(lines, disc, tax)
		if err != nil {
			t.Fatal(err)
		}
		sold, _ := soldLines(priced)

		// Group by the rate each product carries.
		type sum struct{ total, net, tax int64 }
		groups := map[string]*sum{}
		rates := map[string]float64{}
		var net, taxSum int64
		for j, l := range lines {
			key := tax.For(l.Tax).Code()
			if groups[key] == nil {
				groups[key] = &sum{}
			}
			rates[key] = tax.For(l.Tax).Rate
			groups[key].total += priced[j].Net
			groups[key].net += sold[j].Net
			groups[key].tax += sold[j].TaxCents
			net, taxSum = net+sold[j].Net, taxSum+sold[j].TaxCents
			if sold[j].Net < 0 || sold[j].TaxCents < 0 {
				t.Fatalf("case %d line %d: %+v", i, j, sold[j])
			}
		}
		if net != tot.Total-tot.Tax || taxSum != tot.Tax {
			t.Fatalf("case %d: lines add to %d + %d, sale is %+v", i, net, taxSum, tot)
		}
		if tot.Subtotal-tot.OrderDiscount-tot.TaxRemoved != tot.Total-map[bool]int64{true: 0, false: tot.Tax}[tax.Inclusive] {
			t.Fatalf("case %d: %+v", i, tot)
		}
		charged := big.NewInt(tot.Subtotal - tot.OrderDiscount)
		var removed int64
		for key, g := range groups {
			milli := int64(rates[key]*1000 + 0.5)
			// half up of amount × milli / den, with exact integers
			on := func(amount int64) int64 {
				den := int64(100000)
				if tax.Inclusive {
					den += milli
				}
				v := new(big.Rat).SetFrac(new(big.Int).Mul(big.NewInt(amount), big.NewInt(milli)), big.NewInt(den))
				v.Add(v, big.NewRat(1, 2))
				return new(big.Int).Quo(v.Num(), v.Denom()).Int64()
			}
			amount := g.net
			if tax.Inclusive {
				amount += g.tax
			}
			switch {
			case !tax.Exempt:
				if want := on(amount); g.tax != want {
					t.Fatalf("case %d %s: tax %d on %d, want %d", i, key, g.tax, amount, want)
				}
			case tax.Inclusive && tax.NoTaxReduces:
				// What was left is the exclusive amount: the tax on it is
				// what came out, give or take the rounding.
				x := new(big.Int).Quo(new(big.Int).Mul(big.NewInt(amount), big.NewInt(milli)), big.NewInt(100000)).Int64()
				amount += x
				removed += x
			}
			if tax.Exempt && g.tax != 0 {
				t.Fatalf("case %d %s: %d tax on a sale without tax", i, key, g.tax)
			}
			if tot.Subtotal > 0 && !(tax.Exempt && tax.NoTaxReduces) {
				exact := new(big.Rat).SetFrac(new(big.Int).Mul(charged, big.NewInt(g.total)), big.NewInt(tot.Subtotal))
				if off := exact.Sub(exact, new(big.Rat).SetInt64(amount)); off.Abs(off).Cmp(big.NewRat(1, 1)) >= 0 {
					t.Fatalf("case %d %s: share %d is %s from exact", i, key, amount, off.FloatString(3))
				}
			}
		}
		if tax.Exempt && tax.Inclusive && tax.NoTaxReduces {
			if d := removed - tot.TaxRemoved; d < -4 || d > 4 {
				t.Fatalf("case %d: removed %d, want about %d", i, tot.TaxRemoved, removed)
			}
		}

		// Refund every line in random steps.
		shares, ok := ShareSale(sold, net, taxSum, tax.Inclusive)
		if !ok {
			t.Fatalf("case %d: ShareSale refused", i)
		}
		for j, l := range lines {
			var n, x int64
			qty := int64(l.Quantity)
			for before := int64(0); before < qty; {
				after := before + 1 + r.Int63n(qty-before)
				dn, dx := shares[j].Units(before, after, qty)
				if dn < 0 || dx < 0 {
					t.Fatalf("case %d line %d: negative refund", i, j)
				}
				n, x, before = n+dn, x+dx, after
			}
			if n != sold[j].Net || x != sold[j].TaxCents {
				t.Fatalf("case %d line %d: refunds add to %d + %d, line was %+v", i, j, n, x, sold[j])
			}
		}

		// The order things are rung up in never changes the total.
		shuffled := slices.Clone(lines)
		r.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		if _, again, _ := PriceSale(shuffled, disc, tax); again != tot {
			t.Fatalf("case %d: %+v rung up in another order, was %+v", i, again, tot)
		}
	}
}

func TestMixedSaleWorked(t *testing.T) {
	lines := []PriceLine{
		{UnitCents: 10000, Quantity: 1},
		{UnitCents: 10000, Quantity: 1, Tax: &LineTax{"Reduced", TaxTaxable, 5}},
		{UnitCents: 5000, Quantity: 1, Tax: &LineTax{"Zero-rated", TaxZeroRated, 0}},
		{UnitCents: 5000, Quantity: 1, Tax: &LineTax{"Exempt", TaxExempt, 0}},
	}
	priced, tot, err := PriceSale(lines, Discount{Percent: 10}, SaleTax{Rate: 13})
	if err != nil {
		t.Fatal(err)
	}
	// 90.00 at 13% is 11.70 and 90.00 at 5% is 4.50.
	if want := (SaleTotals{ItemsGross: 30000, Subtotal: 30000, OrderDiscount: 3000, Tax: 1620, Total: 28620}); tot != want {
		t.Fatalf("%+v, want %+v", tot, want)
	}
	var amounts []TaxAmount
	for _, p := range priced {
		amounts = append(amounts, TaxAmount{p.Sold.LineTax, p.Sold.Net, p.Sold.TaxCents})
	}
	want := []TaxAmount{{LineTax{"", TaxTaxable, 13}, 9000, 1170}, {LineTax{"Reduced", TaxTaxable, 5}, 9000, 450},
		{LineTax{"Zero-rated", TaxZeroRated, 0}, 4500, 0}, {LineTax{"Exempt", TaxExempt, 0}, 4500, 0}}
	if got := SumTax(amounts); !slices.Equal(got, want) {
		t.Fatalf("%+v, want %+v", got, want)
	}
	// "No tax" on the whole sale wins over every category.
	priced, tot, _ = PriceSale(lines, Discount{}, SaleTax{Rate: 13, Exempt: true})
	if tot.Tax != 0 || tot.Total != 30000 || priced[1].Sold.LineTax != (LineTax{Kind: TaxTaxable}) {
		t.Fatalf("no-tax sale: %+v %+v", tot, priced[1])
	}
}

func TestShareSaleRefusesLinesThatDontAddUp(t *testing.T) {
	good := []TaxedLine{{LineTax: LineTax{Kind: TaxTaxable, Rate: 10}, Total: 100, Net: 100, TaxCents: 10, Taxed: true}}
	if _, ok := ShareSale(good, 100, 11, false); ok {
		t.Error("accepted a sale with a cent more tax than its lines")
	}
	if _, ok := ShareSale(append(good, TaxedLine{Total: 5}), 100, 10, false); ok {
		t.Error("accepted a sale where only some lines keep their tax")
	}
}
