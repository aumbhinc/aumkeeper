package domain

// The free business plan's three cases (#466). A plan with one set of
// numbers hides how much rides on the sales guess, so the page also shows
// the same plan with lower and higher sales. The percentages are fixed
// assumptions, stated on the page, and not a forecast.
const (
	PlanWorstSalesPct   = 75  // worst case: 25% lower sales
	PlanBestSalesPct    = 125 // best case: 25% higher sales
	PlanWorstStartupPct = 120 // worst case: startup costs run 20% over
	PlanCaseMonths      = 12  // months the cash figures cover
	MaxPlanPaybackMonth = 120 // payback later than this is not given as a month
)

// PlanInput is what the visitor typed: whole dollars, MarginPct 0 to 100.
type PlanInput struct {
	Capital, Startup, Revenue, Fixed, MarginPct int64
}

// PlanCase is the outcome of one set of assumptions, in whole dollars.
type PlanCase struct {
	Startup, Revenue int64 // the assumptions used
	MonthlyProfit    int64 // can be negative
	FundingGap       int64 // most extra money needed at any point in the year
	EndingCash       int64 // after PlanCaseMonths months
	// PaybackMonths is the first month by whose end the profits add up to
	// the startup costs; 0 when there are none. It means nothing unless
	// PaysBack is true, which it is not when the plan never earns the costs
	// back or takes longer than MaxPlanPaybackMonth.
	PaybackMonths int64
	PaysBack      bool
}

// PlanCases returns the worst, base and best case. The base case uses the
// visitor's numbers unchanged.
func PlanCases(in PlanInput) (worst, base, best PlanCase) {
	w, b := in, in
	w.Revenue = in.Revenue * PlanWorstSalesPct / 100
	w.Startup = (in.Startup*PlanWorstStartupPct + 99) / 100 // round a cost up
	b.Revenue = in.Revenue * PlanBestSalesPct / 100
	return planCase(w), planCase(in), planCase(b)
}

func planCase(in PlanInput) PlanCase {
	profit := in.Revenue*in.MarginPct/100 - in.Fixed
	cash := in.Capital - in.Startup
	c := PlanCase{
		Startup: in.Startup, Revenue: in.Revenue, MonthlyProfit: profit,
		EndingCash: cash + PlanCaseMonths*profit,
	}
	// Cash moves the same way every month, so its lowest point is either
	// opening day or the last month.
	c.FundingGap = max(0, -cash, -c.EndingCash)
	switch {
	case in.Startup == 0:
		c.PaysBack = profit >= 0
	case profit > 0:
		c.PaybackMonths = (in.Startup + profit - 1) / profit
		c.PaysBack = c.PaybackMonths <= MaxPlanPaybackMonth
	}
	return c
}
