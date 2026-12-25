package domain

import (
	"reflect"
	"testing"
)

// plansOn sets the launch gates as they will be once paid plans are sold
// and Specialist is open, for the length of a test.
func plansOn(t *testing.T) {
	t.Helper()
	ea, cs := EarlyAccess, SpecialistComingSoon
	EarlyAccess, SpecialistComingSoon = false, false
	t.Cleanup(func() { EarlyAccess, SpecialistComingSoon = ea, cs })
}

// The plan comparison (#625) is exact to the cent: a $20,000-a-month shop
// at 60% product cost with 320 paid staff hours at $15.50 and $3,500 of
// other expenses, expecting 5% less product cost, 10 paid hours cut and
// $800 more sales, with two locations.
func TestCalculatePlanProfit(t *testing.T) {
	plansOn(t)
	got := CalculatePlanProfit(PlanProfitInput{
		SalesCents: 2_000_000, ProductCostBP: 6000, LaborTenths: 3200, WageCents: 1550, OtherCents: 350_000, Locations: 2,
		WasteBP: 500, PaidHoursCutTenths: 100, AddedSalesCents: 80_000,
	})
	want := PlanProfit{
		Baseline: PlanProfitBaseline{ProductCostCents: 1_200_000, GrossProfitCents: 800_000, GrossMarginBP: 4000,
			LaborCents: 496_000, ExpensesCents: 846_000, NetProfitCents: -46_000},
		Improvement: PlanProfitImprovement{WasteCents: 60_000, LaborCents: 15_500, AddedGrossCents: 32_000, TotalCents: 107_500, FreeCents: 107_500},
		Plans: []PlanProfitRow{
			{Key: PlanFree, Name: "Free", Interval: BillingMonth, ImprovementCents: 107_500, CostCents: 0, NetChangeCents: 107_500, NetProfitCents: 61_500},
			{Key: PlanStandard, Name: "Intelligent", PriceCents: 6900, Interval: BillingMonth, ImprovementCents: 107_500, CostCents: 6900, NetChangeCents: 100_600, NetProfitCents: 54_600,
				BreakEvenHoursTenths: 45, HasBreakEvenHours: true, // 4.45 hours rounds up to 4.5
				BreakEvenSalesCents: 17_250, HasBreakEvenSales: true},
			// $690 × 2 locations × 52 / 12 = $5,980 a month.
			{Key: PlanSpecialist, Name: "Specialist", PriceCents: 69000, Interval: BillingWeek, PerLocation: true,
				ImprovementCents: 107_500, CostCents: 598_000, NetChangeCents: -490_500, NetProfitCents: -536_500,
				BreakEvenHoursTenths: 3859, HasBreakEvenHours: true, // 385.81 hours rounds up to 385.9
				BreakEvenHoursOverStaff: true, // more than the 320 paid hours
				BreakEvenSalesCents:     1_495_000, HasBreakEvenSales: true},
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
	plansOn(t)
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

// The comparison follows the launch gates: while Specialist is Coming soon
// it has no price, cost or break-even, and while early access lasts a paid
// plan costs nothing today, so it has no break-even either (#1095 review).
func TestCalculatePlanProfitGates(t *testing.T) {
	ea, cs := EarlyAccess, SpecialistComingSoon
	t.Cleanup(func() { EarlyAccess, SpecialistComingSoon = ea, cs })
	in := PlanProfitInput{SalesCents: 2_000_000, ProductCostBP: 6000, LaborTenths: 3200, WageCents: 1550, Locations: 2, PaidHoursCutTenths: 100}
	comingSoon := PlanProfitRow{Key: PlanSpecialist, Name: "Specialist", ComingSoon: true}

	EarlyAccess, SpecialistComingSoon = true, true
	r := CalculatePlanProfit(in)
	if got := r.Plans[1]; !got.FreeInEarlyAccess || got.CostCents != 0 || got.NetChangeCents != 15_500 || got.HasBreakEvenHours || got.HasBreakEvenSales {
		t.Errorf("Intelligent during early access: %+v", got)
	}
	if r.Plans[2] != comingSoon {
		t.Errorf("Specialist while Coming soon: %+v", r.Plans[2])
	}

	EarlyAccess, SpecialistComingSoon = false, true
	r = CalculatePlanProfit(in)
	if got := r.Plans[1]; got.FreeInEarlyAccess || got.CostCents != 6900 || got.BreakEvenHoursTenths != 45 || got.BreakEvenHoursOverStaff {
		t.Errorf("Intelligent once sold: %+v", got)
	}
	if r.Plans[2] != comingSoon {
		t.Errorf("Specialist while Coming soon: %+v", r.Plans[2])
	}
	if r.Plans[0].FreeInEarlyAccess || r.Plans[0].ComingSoon {
		t.Errorf("Free: %+v", r.Plans[0])
	}
}

// Gains the owner marks as needing a paid plan are left out of the Free
// row and kept for paid plans, so Free is not credited with them (the
// founder's choice on #1095, 22 Dec).
func TestCalculatePlanProfitPaidOnlyGains(t *testing.T) {
	plansOn(t)
	in := PlanProfitInput{
		SalesCents: 2_000_000, ProductCostBP: 6000, LaborTenths: 3200, WageCents: 1550, OtherCents: 350_000, Locations: 2,
		WasteBP: 500, PaidHoursCutTenths: 100, AddedSalesCents: 80_000,
		HoursPaidOnly: true, SalesPaidOnly: true, // waste: 60_000; hours: 15_500; sales: 32_000
	}
	r := CalculatePlanProfit(in)
	if r.Improvement.TotalCents != 107_500 || r.Improvement.FreeCents != 60_000 {
		t.Fatalf("improvement %+v", r.Improvement)
	}
	free, intelligent := r.Plans[0], r.Plans[1]
	if free.ImprovementCents != 60_000 || free.NetChangeCents != 60_000 || free.NetProfitCents != 14_000 {
		t.Errorf("Free %+v", free)
	}
	if intelligent.ImprovementCents != 107_500 || intelligent.NetChangeCents != 100_600 || intelligent.NetProfitCents != 54_600 {
		t.Errorf("Intelligent %+v", intelligent)
	}
	if intelligent.NetProfitCents <= free.NetProfitCents {
		t.Error("with the gains marked, Intelligent should come out ahead of Free here")
	}

	// Every gain marked: Free keeps today's profit exactly.
	in.WastePaidOnly = true
	r = CalculatePlanProfit(in)
	if r.Improvement.FreeCents != 0 || r.Plans[0].NetProfitCents != r.Baseline.NetProfitCents {
		t.Errorf("all marked: %+v / %+v", r.Improvement, r.Plans[0])
	}

	// During early access a paid plan costs nothing today but still keeps
	// the marked gains, and Specialist stays Coming soon.
	EarlyAccess, SpecialistComingSoon = true, true
	r = CalculatePlanProfit(in)
	if p := r.Plans[1]; !p.FreeInEarlyAccess || p.ImprovementCents != 107_500 || p.NetChangeCents != 107_500 {
		t.Errorf("Intelligent in early access %+v", p)
	}
	if !r.Plans[2].ComingSoon || r.Plans[2].ImprovementCents != 0 {
		t.Errorf("Specialist %+v", r.Plans[2])
	}
}
