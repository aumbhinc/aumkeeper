package domain

import (
	"math/big"
	"math/rand"
	"testing"
)

func TestSaleTaxInsideThePrice(t *testing.T) {
	for _, tc := range []struct {
		rate       float64
		total, tax int64
	}{
		{13, 11300, 1300}, // Rs 113.00 holds Rs 13.00 on Rs 100.00
		{13, 10000, 1150}, // 11.504… → 11.50
		{13, 0, 0},
		{13, 1, 0},
		{8.25, 10825, 825},
		{100.0 / 3, 0, 0},
		{25, 10, 2},  // exactly 2
		{100, 1, 1},  // exactly half a cent rounds up
		{0, 5000, 0}, // no rate, no tax
	} {
		if got := (SaleTax{Rate: tc.rate, Inclusive: true}).On(tc.total); got != tc.tax {
			t.Errorf("%v%% inside %d = %d, want %d", tc.rate, tc.total, got, tc.tax)
		}
	}
	incl := SaleTax{Rate: 13, Inclusive: true}
	if incl.Net(113) != 100 || (SaleTax{Rate: 13}).Net(113) != 113 {
		t.Errorf("net of 113: %v inclusive, %v added", incl.Net(113), (SaleTax{Rate: 13}).Net(113))
	}
}

// Any sale, priced both ways: net + tax is the total to the cent, tax is the
// exact amount rounded half up, and the added path is the formula it has
// always been.
func TestPriceSaleReconcilesBothWays(t *testing.T) {
	r := rand.New(rand.NewSource(1339))
	for i := range 20000 {
		lines := make([]PriceLine, 1+r.Intn(6))
		for j := range lines {
			lines[j] = PriceLine{UnitCents: r.Int63n(5_000_000), Quantity: 1 + r.Intn(40)}
			switch r.Intn(3) {
			case 0:
				lines[j].Discount = Discount{Percent: float64(r.Intn(100001)) / 1000}
			case 1:
				lines[j].Discount = Discount{Amount: Dollars(r.Int63n(lines[j].UnitCents + 1))}
			}
		}
		var disc Discount
		if r.Intn(2) == 0 {
			disc.Percent = float64(r.Intn(100001)) / 1000
		}
		rate := float64(r.Intn(30001)) / 1000
		milli := int64(rate*1000 + 0.5)
		for _, inclusive := range []bool{false, true} {
			priced, tot, err := PriceSale(lines, disc, SaleTax{Rate: rate, Inclusive: inclusive})
			if err != nil {
				t.Fatal(err)
			}
			var sum int64
			for _, l := range priced {
				sum += l.Net
			}
			charged := tot.Subtotal - tot.OrderDiscount
			net := tot.Total - tot.Tax
			if sum != tot.Subtotal || net < 0 || tot.Tax < 0 {
				t.Fatalf("case %d: %+v from lines adding to %d", i, tot, sum)
			}
			num, den := big.NewInt(charged), big.NewInt(100000)
			num.Mul(num, big.NewInt(milli))
			if inclusive {
				den.SetInt64(100000 + milli)
				if tot.Total != charged {
					t.Fatalf("case %d: inclusive total %d, want the %d charged", i, tot.Total, charged)
				}
			} else if tot.Total != charged+tot.Tax || tot.Tax != (charged*milli+50000)/100000 {
				t.Fatalf("case %d: added tax changed: %+v at %v%%", i, tot, rate)
			}
			// half up: floor((2·num + den) / 2·den)
			num.Mul(num, big.NewInt(2)).Add(num, den)
			if want := num.Quo(num, den.Mul(den, big.NewInt(2))).Int64(); tot.Tax != want {
				t.Fatalf("case %d (inclusive %v): tax %d, want %d of %d at %v%%", i, inclusive, tot.Tax, want, charged, rate)
			}
		}
	}
}
