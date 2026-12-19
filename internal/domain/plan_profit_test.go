package domain

import (
	"reflect"
	"testing"
)

// The plan comparison (#625) is exact to the cent: a $20,000-a-month shop
// at 60% product cost with 320 staff hours at $15.50 and $3,500 of other
// expenses, expecting 5% less product cost, 10 hours saved and $800 more
// sales, with two locations.
func TestCalculatePlanProfit(t *testing.T) {
	got := CalculatePlanProfit(PlanProfitInput{
		SalesCents: 2_000_000, ProductCostBP: 6000, LaborTenths: 3200, WageCents: 1550, OtherCents: 350_000, Locations: 2,
		WasteBP: 500, HoursSavedTenths: 100, AddedSalesCents: 80_000,
	})
	want := PlanProfit{
		Baseline: PlanProfitBaseline{ProductCostCents: 1_200_000, GrossProfitCents: 800_000, GrossMarginBP: 4000,
			LaborCents: 496_000, ExpensesCents: 846_000, NetProfitCents: -46_000},
		Improvement: PlanProfitImprovement{WasteCents: 60_000, LaborCents: 15_500, AddedGrossCents: 32_000, TotalCents: 107_500},
		Plans: []PlanProfitRow{
			{Key: PlanFree, Name: "Free", Interval: BillingMonth, Orderable: true, CostCents: 0, NetChangeCents: 107_500, NetProfitCents: 61_500},
			{Key: PlanStandard, Name: "Intelligent", PriceCents: 6900, Interval: BillingMonth, Orderable: true, CostCents: 6900, NetChangeCents: 100_600, NetProfitCents: 54_600,
				BreakEvenHoursTenths: 45, HasBreakEvenHours: true, // 4.45 hours rounds up to 4.5
				BreakEvenSalesCents: 17_250, HasBreakEvenSales: true},
			// $690 × 2 locations × 52 / 12 = $5,980 a month.
			{Key: PlanSpecialist, Name: "Specialist", PriceCents: 69000, Interval: BillingWeek, PerLocation: true,
				Orderable: !SpecialistComingSoon, CostCents: 598_000, NetChangeCents: -490_500, NetProfitCents: -536_500,
				BreakEvenHoursTenths: 3859, HasBreakEvenHours: true, // 385.81 hours rounds up to 385.9
				BreakEvenSalesCents: 1_495_000, HasBreakEvenSales: true},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

// Without a wage, a margin, or any expected improvement, the comparison
// still works: no break-even where it can't be worked out, and each plan
// changes net profit by exactly its price.
func TestCalculatePlanProfitEdges(t *testing.T) {
	r := CalculatePlanProfit(PlanProfitInput{SalesCents: 1_000_001, ProductCostBP: 10000, OtherCents: 5})
	if r.Baseline.GrossProfitCents != 0 || r.Baseline.GrossMarginBP != 0 || r.Baseline.NetProfitCents != -5 {
		t.Errorf("baseline %+v", r.Baseline)
	}
	for _, p := range r.Plans {
		if p.HasBreakEvenHours || p.HasBreakEvenSales {
			t.Errorf("%s: break-even with no wage and no margin: %+v", p.Name, p)
		}
		if p.NetChangeCents != -p.CostCents || p.NetProfitCents != -5-p.CostCents {
			t.Errorf("%s: %+v", p.Name, p)
		}
	}
	// Zero locations is treated as one.
	if c := r.Plans[2].CostCents; c != 299_000 {
		t.Errorf("Specialist for one location = %d, want 299000", c)
	}
	// Half-cent rounding: 33.335% of $1.00 is 33.335 cents.
	r = CalculatePlanProfit(PlanProfitInput{SalesCents: 100, ProductCostBP: 3334})
	if r.Baseline.ProductCostCents != 33 || r.Baseline.GrossProfitCents != 67 || r.Baseline.GrossMarginBP != 6700 {
		t.Errorf("rounding %+v", r.Baseline)
	}
	if got := mulDivRound(-5, 1, 10); got != -1 {
		t.Errorf("mulDivRound(-5,1,10) = %d, want -1 (half away from zero)", got)
	}
}
