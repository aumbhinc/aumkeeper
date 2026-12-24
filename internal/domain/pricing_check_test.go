package domain

import (
	"errors"
	"math"
	"strings"
	"testing"

	"aumkeeper/internal/currency"
)

func TestPricingEvaluate(t *testing.T) {
	// $12.50 price, $7.25 cost: $5.25 a unit; $1,500 fixed; 400 units.
	s := PricingScenario{PriceCents: 1250, UnitCostCents: 725, FixedCents: 150000, Units: 400}
	r, err := s.Evaluate(currency.For("USD"))
	if err != nil {
		t.Fatal(err)
	}
	if r.ContributionCents != 525 || !r.Reachable || r.Explanation != "" {
		t.Fatalf("contribution %d reachable %v explanation %q", r.ContributionCents, r.Reachable, r.Explanation)
	}
	// 150000 / 525 = 285.7, rounded up so the plan never looks better than it is.
	if r.BreakEvenUnits != 286 || r.BreakEvenRevenueCents != 286*1250 {
		t.Errorf("break-even %d units, %d cents", r.BreakEvenUnits, r.BreakEvenRevenueCents)
	}
	want := []PricingLevel{
		{Percent: 75, Units: 300, RevenueCents: 375000, ProfitCents: 300*525 - 150000, CoversBreakEven: true},
		{Percent: 100, Units: 400, RevenueCents: 500000, ProfitCents: 60000, CoversBreakEven: true},
		{Percent: 125, Units: 500, RevenueCents: 625000, ProfitCents: 112500, CoversBreakEven: true},
	}
	for i, w := range want {
		if r.Levels[i] != w {
			t.Errorf("level %d: %+v, want %+v", i, r.Levels[i], w)
		}
	}
}

func TestPricingBreakEvenRoundsUp(t *testing.T) {
	for _, tc := range []struct {
		fixed, contribution, want int64
	}{
		{1000, 300, 4}, // 3.33 -> 4
		{900, 300, 3},  // exact
		{1, 300, 1},
		{0, 300, 0},
	} {
		s := PricingScenario{PriceCents: 300 + 100, UnitCostCents: 100, FixedCents: tc.fixed, Units: 10}
		r, err := s.Evaluate(currency.For("USD"))
		if err != nil || r.BreakEvenUnits != tc.want {
			t.Errorf("fixed %d: break-even %d (%v), want %d", tc.fixed, r.BreakEvenUnits, err, tc.want)
		}
	}
}

// Volume at each level rounds half up to a whole unit.
func TestPricingVolumeRounding(t *testing.T) {
	for _, tc := range []struct {
		units           int64
		l75, l100, l125 int64
	}{
		{3, 2, 3, 4},    // 2.25, 3, 3.75
		{2, 2, 2, 3},    // 1.5, 2, 2.5
		{1, 1, 1, 1},    // 0.75, 1, 1.25
		{10, 8, 10, 13}, // 7.5, 10, 12.5
	} {
		r, err := PricingScenario{PriceCents: 500, UnitCostCents: 100, Units: tc.units}.Evaluate(currency.For("USD"))
		if err != nil {
			t.Fatal(err)
		}
		got := []int64{r.Levels[0].Units, r.Levels[1].Units, r.Levels[2].Units}
		if got[0] != tc.l75 || got[1] != tc.l100 || got[2] != tc.l125 {
			t.Errorf("%d units: %v, want %d/%d/%d", tc.units, got, tc.l75, tc.l100, tc.l125)
		}
	}
}

func TestPricingShortOfBreakEven(t *testing.T) {
	// Break-even is 4 units; 75% of 4 is 3.
	r, err := PricingScenario{PriceCents: 400, UnitCostCents: 100, FixedCents: 1000, Units: 4}.Evaluate(currency.For("USD"))
	if err != nil {
		t.Fatal(err)
	}
	if r.BreakEvenUnits != 4 || r.Levels[0].CoversBreakEven || r.Levels[0].ShortUnits != 1 || !r.Levels[1].CoversBreakEven {
		t.Fatalf("%+v", r)
	}
	if r.Levels[0].ProfitCents != 3*300-1000 {
		t.Errorf("75%% profit %d", r.Levels[0].ProfitCents)
	}
}

func TestPricingLossCases(t *testing.T) {
	// Negative contribution: every sale loses $2.00 and more sales lose more.
	r, err := PricingScenario{PriceCents: 500, UnitCostCents: 700, FixedCents: 1000, Units: 10}.Evaluate(currency.For("USD"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Reachable || r.BreakEvenUnits != 0 || !strings.Contains(r.Explanation, "loses $2.00") {
		t.Fatalf("negative contribution: %+v", r)
	}
	if r.Levels[0].ProfitCents != -2600 || r.Levels[1].ProfitCents != -3000 || r.Levels[2].ProfitCents != -3600 {
		t.Errorf("profits %d %d %d", r.Levels[0].ProfitCents, r.Levels[1].ProfitCents, r.Levels[2].ProfitCents)
	}
	for _, l := range r.Levels {
		if l.CoversBreakEven || l.ShortUnits != 0 {
			t.Errorf("level %d should not claim a break-even: %+v", l.Percent, l)
		}
	}

	// Zero contribution with fixed costs: sales add nothing.
	r, _ = PricingScenario{PriceCents: 500, UnitCostCents: 500, FixedCents: 1000, Units: 10}.Evaluate(currency.For("USD"))
	if r.Reachable || !strings.Contains(r.Explanation, "exactly what it costs") || r.Levels[1].ProfitCents != -1000 {
		t.Errorf("zero contribution: %+v", r)
	}

	// Zero contribution and no fixed costs: nothing to explain, profit is zero.
	r, _ = PricingScenario{PriceCents: 500, UnitCostCents: 500, Units: 10}.Evaluate(currency.For("USD"))
	if !r.Reachable || r.BreakEvenUnits != 0 || r.Explanation != "" || r.Levels[1].ProfitCents != 0 {
		t.Errorf("free of fixed costs: %+v", r)
	}
}

func TestPricingInvalid(t *testing.T) {
	ok := PricingScenario{PriceCents: 1000, UnitCostCents: 400, FixedCents: 5000, Units: 10}
	for name, mut := range map[string]func(*PricingScenario){
		"zero price":     func(s *PricingScenario) { s.PriceCents = 0 },
		"negative price": func(s *PricingScenario) { s.PriceCents = -1 },
		"huge price":     func(s *PricingScenario) { s.PriceCents = MaxPricingUnitCents + 1 },
		"negative cost":  func(s *PricingScenario) { s.UnitCostCents = -1 },
		"huge cost":      func(s *PricingScenario) { s.UnitCostCents = MaxPricingUnitCents + 1 },
		"negative fixed": func(s *PricingScenario) { s.FixedCents = -1 },
		"huge fixed":     func(s *PricingScenario) { s.FixedCents = MaxPricingFixedCents + 1 },
		"zero units":     func(s *PricingScenario) { s.Units = 0 },
		"huge units":     func(s *PricingScenario) { s.Units = MaxPricingUnits + 1 },
	} {
		s := ok
		mut(&s)
		if _, err := s.Evaluate(currency.For("USD")); !errors.Is(err, ErrInvalidPricingScenario) {
			t.Errorf("%s: err %v", name, err)
		}
	}
	// Break-even sales (units x price) must fit in int64: a one-cent
	// contribution with the largest price and fixed costs would not.
	over := PricingScenario{PriceCents: MaxPricingUnitCents, UnitCostCents: MaxPricingUnitCents - 1, FixedCents: MaxPricingFixedCents, Units: 1}
	if _, err := over.Evaluate(currency.For("USD")); !errors.Is(err, ErrInvalidPricingScenario) {
		t.Errorf("overflowing break-even revenue accepted: %v", err)
	}
	// The largest values that pass do not overflow.
	big := PricingScenario{PriceCents: MaxPricingUnitCents, UnitCostCents: MaxPricingUnitCents - 1, FixedCents: math.MaxInt64 / MaxPricingUnitCents, Units: MaxPricingUnits}
	r, err := big.Evaluate(currency.For("USD"))
	if err != nil || r.BreakEvenRevenueCents <= 0 {
		t.Fatalf("%v %+v", err, r)
	}
}
