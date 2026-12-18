package domain

import "testing"

func TestAIEconomicsArithmetic(t *testing.T) {
	for _, c := range []struct {
		milli, want int64
	}{{0, 0}, {-5, 0}, {1, 1}, {999, 1}, {1000, 1}, {1001, 2}} {
		if got := CentsUp(c.milli); got != c.want {
			t.Errorf("CentsUp(%d) = %d, want %d", c.milli, got, c.want)
		}
	}

	intelligent := AIBusinessCost{Plan: PlanStandard, RevenueCents: 6900}
	for _, c := range []struct {
		milli int64
		bp    int64
		alert bool
	}{
		{0, 0, false},
		{1, 1, false},               // any cost shows, rounded up
		{1_380_000 - 1, 2000, true}, // $13.80 less a millicent rounds up to 20.00%
		{1_379_310, 1999, false},    // just under 20%
		{1_500_000, 2174, true},     // the default $15 cap: 21.74%
		{6_900_000, 10000, true},    // AI costs the whole plan
	} {
		b := intelligent
		b.Millicents = c.milli
		bp, ok := b.CostShareBasisPoints()
		if !ok || bp != c.bp || b.Alert() != c.alert {
			t.Errorf("%d millicents: share %d ok %v alert %v, want %d true %v", c.milli, bp, ok, b.Alert(), c.bp, c.alert)
		}
	}
	free := AIBusinessCost{Millicents: 5_000}
	if _, ok := free.CostShareBasisPoints(); ok || free.Alert() {
		t.Error("a business that pays nothing has no share and no alert")
	}

	if got := (AIFeatureCost{Calls: 3, Millicents: 10}).MillicentsPerCall(); got != 4 {
		t.Errorf("per call = %d, want 4 (rounded up)", got)
	}
	if got := (AIFeatureCost{}).MillicentsPerCall(); got != 0 {
		t.Errorf("no calls = %d", got)
	}

	e := AIEconomics{
		Businesses: []AIBusinessCost{
			{Plan: PlanStandard, RevenueCents: 6900, Millicents: 400_000},
			{Millicents: 50_500},
		},
		PublicMillicents: 1_000,
		RevenueCents:     13800, // a second paying business made no calls
	}
	if got := e.TotalMillicents(); got != 451_500 {
		t.Errorf("total = %d", got)
	}
	if got := e.UnfundedMillicents(); got != 51_500 {
		t.Errorf("unfunded = %d", got)
	}
	if got := e.MarginAfterAICents(); got != 13800-452 {
		t.Errorf("margin = %d, want %d", got, 13800-452)
	}
}
