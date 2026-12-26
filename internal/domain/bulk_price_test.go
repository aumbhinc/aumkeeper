package domain

import "testing"

func TestPriceChangeAfter(t *testing.T) {
	added, inside := SaleTax{Rate: 8.25}, SaleTax{Rate: 13, Inclusive: true}
	for _, tc := range []struct {
		name                string
		c                   PriceChange
		before, shelf, cost int64
		tax                 SaleTax
		want                int64
		left                string
	}{
		{"5% up", PriceChange{Action: PriceByPercent, Amount: 500}, 199, 0, 0, added, 209, ""},
		{"half a cent rounds up", PriceChange{Action: PriceByPercent, Amount: 5000}, 1, 0, 0, added, 2, ""},
		{"10% down", PriceChange{Action: PriceByPercent, Amount: -1000}, 499, 0, 0, added, 449, ""},
		{"12.75% up", PriceChange{Action: PriceByPercent, Amount: 1275}, 1000, 0, 0, added, 1128, ""},
		{"25 cents up", PriceChange{Action: PriceByAmount, Amount: 25}, 199, 0, 0, added, 224, ""},
		{"down to nothing", PriceChange{Action: PriceByAmount, Amount: -199}, 199, 0, 0, added, 0, PriceLeftRange},
		{"no price yet", PriceChange{Action: PriceByAmount, Amount: 25}, 0, 0, 100, added, 0, PriceLeftNoPrice},
		{"too high", PriceChange{Action: PriceByPercent, Amount: 100000}, PriceMaxCents, 0, 0, added, 0, PriceLeftRange},
		{"30% margin", PriceChange{Action: PriceToMargin, Amount: 3000}, 100, 0, 100, added, 143, ""},
		{"margin without a price", PriceChange{Action: PriceToMargin, Amount: 5000}, 0, 0, 100, added, 200, ""},
		{"margin without a cost", PriceChange{Action: PriceToMargin, Amount: 3000}, 100, 0, 0, added, 0, PriceLeftNoCost},
		{"margin ending in 99", PriceChange{Action: PriceToMargin, Amount: 3000, End: End99}, 100, 0, 140, added, 299, ""},
		{"margin with tax inside", PriceChange{Action: PriceToMargin, Amount: 5000}, 100, 0, 5000, inside, 11300, ""},
		{"nearest 99", PriceChange{Action: PriceByPercent, Amount: 1000, End: End99}, 400, 0, 0, added, 499, ""},
		{"a raise never lowers", PriceChange{Action: PriceByPercent, Amount: 500, End: End99}, 230, 0, 0, added, 299, ""},
		{"a cut never raises", PriceChange{Action: PriceByPercent, Amount: -500, End: End99}, 480, 0, 0, added, 399, ""},
		{"a cut below the ending", PriceChange{Action: PriceByPercent, Amount: -500, End: End99}, 60, 0, 0, added, 0, PriceLeftRange},
		{"ends in 9", PriceChange{Action: PriceByAmount, Amount: 10, End: EndNine}, 199, 0, 0, added, 209, ""},
		{"whole", PriceChange{Action: PriceByPercent, Amount: 1000, End: EndWhole}, 455, 0, 0, added, 500, ""},
		{"same as the shelf", PriceChange{Price: PriceOnline, Action: PriceToShelf}, 100, 249, 0, added, 249, ""},
	} {
		got, left := tc.c.After(tc.before, tc.shelf, tc.cost, tc.tax)
		if got != tc.want || left != tc.left {
			t.Errorf("%s: %d %q, want %d %q", tc.name, got, left, tc.want, tc.left)
		}
	}
}

// Whatever the price, cost, tax and ending: the margin asked for is reached,
// no lower price would reach it, a raise never lowers and a cut never raises.
func TestPriceChangeRules(t *testing.T) {
	taxes := []SaleTax{{}, {Rate: 8.25}, {Rate: 13, Inclusive: true}, {Rate: 0.125, Inclusive: true}, {Rate: 100, Inclusive: true}}
	for _, tax := range taxes {
		for _, m := range []int64{100, 1999, 3000, 6667, 9500} {
			for cost := int64(1); cost < 3000; cost += 7 {
				c := PriceChange{Price: PriceShelf, Action: PriceToMargin, Amount: m}
				p, left := c.After(1, 0, cost, tax)
				got, ok := PriceMargin(p, cost, tax)
				if left != "" || !ok || got < m {
					t.Fatalf("tax %+v margin %d cost %d: price %d has margin %d %q", tax, m, cost, p, got, left)
				}
				if lower, ok := PriceMargin(p-1, cost, tax); ok && lower >= m {
					t.Fatalf("tax %+v margin %d cost %d: %d is one cent too much", tax, m, cost, p)
				}
				for _, end := range PriceEnds {
					c.End = end.Value
					if q, _ := c.After(1, 0, cost, tax); q < p || q >= p+100 {
						t.Fatalf("margin %d cost %d ending %q: %d after %d", m, cost, end.Value, q, p)
					}
				}
			}
		}
	}
	for _, end := range PriceEnds {
		step, rest := endStep(end.Value)
		for before := int64(1); before < 1500; before++ {
			for _, a := range []int64{-9000, -500, -1, 1, 500, 2500} {
				got, left := PriceChange{Action: PriceByPercent, Amount: a, End: end.Value}.After(before, 0, 0, SaleTax{})
				if left != "" {
					continue
				}
				if (a > 0 && got < before) || (a < 0 && got > before) || got%step != rest%step {
					t.Fatalf("%d by %d ending %q: %d", before, a, end.Value, got)
				}
			}
		}
	}
}

func TestPriceChangeCheckAndCode(t *testing.T) {
	good := []PriceChange{
		{PriceShelf, PriceByPercent, -550, End99}, {PriceOnline, PriceToShelf, 0, EndAny},
		{PriceWholesale, PriceToMargin, 2500, EndNine}, {PriceShelf, PriceByAmount, 25, EndWhole},
	}
	for _, c := range good {
		if got, ok := PriceChangeOf(c.Price, c.Code()); !ok || got != c {
			t.Errorf("%+v came back as %+v %v", c, got, ok)
		}
	}
	for _, c := range []PriceChange{
		{}, {Price: "cost", Action: PriceByPercent, Amount: 1}, {PriceShelf, PriceByPercent, 0, ""}, {PriceShelf, PriceByPercent, -9001, ""},
		{PriceShelf, PriceToMargin, 9501, ""}, {PriceShelf, PriceToShelf, 0, ""}, {PriceOnline, PriceToShelf, 0, End99}, {PriceShelf, PriceByAmount, 5, "5"}, {PriceShelf, "set", 5, ""},
	} {
		if c.Check() == nil {
			t.Errorf("%+v was accepted", c)
		}
	}
	for _, s := range []string{"", "percent:5", "percent:x:", "percent:0:", "set:Cook:"} {
		if _, ok := PriceChangeOf(PriceShelf, s); ok {
			t.Errorf("%q was read", s)
		}
	}
	if m, ok := PriceMargin(100, 150, SaleTax{}); !ok || m != -5000 {
		t.Errorf("a loss has margin %d %v", m, ok)
	}
}
