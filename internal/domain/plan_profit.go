package domain

// The plan profitability calculator (#625): a business owner's own monthly
// figures, and the improvements they expect, set against what each plan
// costs. Every amount is whole cents and every share is basis points
// (hundredths of a percent), so the arithmetic is exact. Nothing here is a
// measured result: the inputs are the owner's estimates, and the outputs say
// what those estimates imply. AumKeeper promises none of the improvements.

// PlanProfitInput is one month of a business, as its owner estimates it.
type PlanProfitInput struct {
	SalesCents    int64 // monthly sales
	ProductCostBP int64 // cost of the goods sold, as a share of sales
	LaborTenths   int64 // paid staff hours a month, in tenths of an hour
	WageCents     int64 // cost of one paid staff hour
	OtherCents    int64 // rent and every other monthly expense
	Locations     int64 // locations, for the Specialist price (at least 1)

	// The improvements the owner expects, all optional (zero is none).
	WasteBP int64 // share of product cost saved: less waste, spoilage and overstock
	// PaidHoursCutTenths is paid staff hours the owner would stop paying
	// for each month, in tenths of an hour. Only hours that come off payroll
	// count: the owner's own time, or staff time moved to other work, saves
	// no cash.
	PaidHoursCutTenths int64
	AddedSalesCents    int64 // additional monthly sales, for example online

	// The owner marks which improvements need a paid plan (for example
	// help from Aum): those are left out of the Free row, so Free is
	// not credited with gains it can't deliver.
	WastePaidOnly, HoursPaidOnly, SalesPaidOnly bool
}

// PlanProfitBaseline is the business as it is today, from the inputs.
type PlanProfitBaseline struct {
	ProductCostCents int64
	GrossProfitCents int64
	GrossMarginBP    int64
	LaborCents       int64
	ExpensesCents    int64 // labor and other expenses
	NetProfitCents   int64
}

// PlanProfitImprovement is what the owner's expected improvements are
// worth a month with a paid plan. FreeCents is the part the owner expects
// without one (the gains not marked as needing a paid plan).
type PlanProfitImprovement struct {
	WasteCents      int64 // product cost saved
	LaborCents      int64 // paid staff hours cut, at the wage
	AddedGrossCents int64 // gross profit on the additional sales
	TotalCents      int64
	FreeCents       int64
}

// PlanProfitRow is one plan's line in the comparison.
type PlanProfitRow struct {
	Key, Name string
	// PriceCents and Interval are the catalog price, per location when
	// PerLocation.
	PriceCents  int64
	Interval    BillingInterval
	PerLocation bool
	// ComingSoon is true while the plan can't be ordered (Specialist is
	// "Coming soon", SpecialistComingSoon). Such a plan has no price on
	// public pages, so its row carries no cost, net or break-even.
	ComingSoon bool
	// FreeInEarlyAccess is true for a paid plan while EarlyAccess is on:
	// nothing is charged, so its cost today is zero and it has no
	// break-even.
	FreeInEarlyAccess bool
	// ImprovementCents is the expected improvement with this plan: the
	// whole of it for a paid plan, only the gains not marked as needing a
	// paid plan for Free. While EarlyAccess is on, the Free row is Free
	// after early access: today every business has every feature.
	ImprovementCents int64
	// CostCents is what the plan costs a month today: the price
	// normalized to a month, or zero (see ComingSoon, FreeInEarlyAccess).
	CostCents int64
	// NetChangeCents is ImprovementCents less the plan's cost; it can be
	// negative.
	NetChangeCents int64
	// NetProfitCents is the baseline net profit plus NetChangeCents.
	NetProfitCents int64
	// BreakEvenHoursTenths is how many staff hours a month the plan must
	// save, at the wage entered, to pay for itself, rounded up to a tenth.
	// HasBreakEvenHours is false when no wage was entered or the plan is
	// free.
	BreakEvenHoursTenths int64
	HasBreakEvenHours    bool
	// BreakEvenHoursOverStaff is true when the plan would need more paid
	// hours cut than the business pays for, so hours alone can't pay for
	// it.
	BreakEvenHoursOverStaff bool
	// BreakEvenSalesCents is how much more a month the business must sell,
	// at its gross margin, for the plan to pay for itself, rounded up.
	// HasBreakEvenSales is false when the margin is not positive or the
	// plan is free.
	BreakEvenSalesCents int64
	HasBreakEvenSales   bool
}

// PlanProfit is the calculator's result.
type PlanProfit struct {
	Baseline    PlanProfitBaseline
	Improvement PlanProfitImprovement
	Plans       []PlanProfitRow // Free, Intelligent, Specialist
}

// mulDivRound returns a*b/c rounded half away from zero; c > 0.
func mulDivRound(a, b, c int64) int64 {
	n := a * b
	if n < 0 {
		return -((-n + c/2) / c)
	}
	return (n + c/2) / c
}

// mulDivUp returns a*b/c rounded up, for amounts a plan must reach; a, b
// are not negative and c > 0.
func mulDivUp(a, b, c int64) int64 { return (a*b + c - 1) / c }

// CalculatePlanProfit works out the comparison. Inputs are assumed to be
// validated: amounts not negative, shares at most 100%, one location or
// more. It follows the launch gates as they stand: a plan that is Coming
// soon is shown without a price, and paid plans cost nothing during early
// access.
func CalculatePlanProfit(in PlanProfitInput) PlanProfit {
	var out PlanProfit
	b := &out.Baseline
	b.ProductCostCents = mulDivRound(in.SalesCents, in.ProductCostBP, 10000)
	b.GrossProfitCents = in.SalesCents - b.ProductCostCents
	if in.SalesCents > 0 {
		b.GrossMarginBP = mulDivRound(b.GrossProfitCents, 10000, in.SalesCents)
	}
	b.LaborCents = mulDivRound(in.LaborTenths, in.WageCents, 10)
	b.ExpensesCents = b.LaborCents + in.OtherCents
	b.NetProfitCents = b.GrossProfitCents - b.ExpensesCents

	im := &out.Improvement
	im.WasteCents = mulDivRound(b.ProductCostCents, in.WasteBP, 10000)
	im.LaborCents = mulDivRound(in.PaidHoursCutTenths, in.WageCents, 10)
	im.AddedGrossCents = mulDivRound(in.AddedSalesCents, 10000-in.ProductCostBP, 10000)
	im.TotalCents = im.WasteCents + im.LaborCents + im.AddedGrossCents
	im.FreeCents = im.TotalCents
	for _, g := range []struct {
		paidOnly bool
		cents    int64
	}{{in.WastePaidOnly, im.WasteCents}, {in.HoursPaidOnly, im.LaborCents}, {in.SalesPaidOnly, im.AddedGrossCents}} {
		if g.paidOnly {
			im.FreeCents -= g.cents
		}
	}

	locations := in.Locations
	if locations < 1 {
		locations = 1
	}
	for _, p := range Catalog() {
		qty := 1
		if p.PerLocation {
			qty = int(locations)
		}
		row := PlanProfitRow{Key: p.Key, Name: p.Name, PriceCents: int64(p.Rate.UnitCents), Interval: p.Rate.Interval,
			PerLocation: p.PerLocation, CostCents: int64(p.Rate.MonthlyCents(qty))}
		switch {
		case !p.Available():
			row = PlanProfitRow{Key: p.Key, Name: p.Name, ComingSoon: true}
			out.Plans = append(out.Plans, row)
			continue
		case EarlyAccess && row.CostCents > 0:
			row.FreeInEarlyAccess, row.CostCents = true, 0
		}
		row.ImprovementCents = im.TotalCents
		if p.Rate.UnitCents == 0 {
			row.ImprovementCents = im.FreeCents
		}
		row.NetChangeCents = row.ImprovementCents - row.CostCents
		row.NetProfitCents = b.NetProfitCents + row.NetChangeCents
		if row.CostCents > 0 && in.WageCents > 0 {
			row.BreakEvenHoursTenths, row.HasBreakEvenHours = mulDivUp(row.CostCents, 10, in.WageCents), true
			row.BreakEvenHoursOverStaff = row.BreakEvenHoursTenths > in.LaborTenths
		}
		if margin := 10000 - in.ProductCostBP; row.CostCents > 0 && margin > 0 {
			row.BreakEvenSalesCents, row.HasBreakEvenSales = mulDivUp(row.CostCents, 10000, margin), true
		}
		out.Plans = append(out.Plans, row)
	}
	return out
}
