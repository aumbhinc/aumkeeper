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
	LaborTenths   int64 // staff hours a month, in tenths of an hour
	WageCents     int64 // cost of one staff hour
	OtherCents    int64 // rent and every other monthly expense
	Locations     int64 // locations, for the Specialist price (at least 1)

	// The improvements the owner expects, all optional (zero is none).
	WasteBP          int64 // share of product cost saved: less waste, spoilage and overstock
	HoursSavedTenths int64 // staff hours saved a month, in tenths of an hour
	AddedSalesCents  int64 // additional monthly sales, for example online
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
// worth a month, the same whichever plan they choose.
type PlanProfitImprovement struct {
	WasteCents      int64 // product cost saved
	LaborCents      int64 // staff hours saved at the wage
	AddedGrossCents int64 // gross profit on the additional sales
	TotalCents      int64
}

// PlanProfitRow is one plan's line in the comparison.
type PlanProfitRow struct {
	Key, Name string
	// PriceCents and Interval are the catalog price, per location when
	// PerLocation.
	PriceCents  int64
	Interval    BillingInterval
	PerLocation bool
	// Orderable is false while the plan can't be ordered (Specialist is
	// coming soon).
	Orderable bool
	// CostCents is the plan's price normalized to a month.
	CostCents int64
	// NetChangeCents is the improvement less the plan's cost; it can be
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
// more.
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
	im.LaborCents = mulDivRound(in.HoursSavedTenths, in.WageCents, 10)
	im.AddedGrossCents = mulDivRound(in.AddedSalesCents, 10000-in.ProductCostBP, 10000)
	im.TotalCents = im.WasteCents + im.LaborCents + im.AddedGrossCents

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
			PerLocation: p.PerLocation, Orderable: p.Available(), CostCents: int64(p.Rate.MonthlyCents(qty))}
		row.NetChangeCents = im.TotalCents - row.CostCents
		row.NetProfitCents = b.NetProfitCents + row.NetChangeCents
		if row.CostCents > 0 && in.WageCents > 0 {
			row.BreakEvenHoursTenths, row.HasBreakEvenHours = mulDivUp(row.CostCents, 10, in.WageCents), true
		}
		if margin := 10000 - in.ProductCostBP; row.CostCents > 0 && margin > 0 {
			row.BreakEvenSalesCents, row.HasBreakEvenSales = mulDivUp(row.CostCents, 10000, margin), true
		}
		out.Plans = append(out.Plans, row)
	}
	return out
}
