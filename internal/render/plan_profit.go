package render

// PlanProfitView is the free plan profitability calculator (#625): the
// owner's own figures as typed, and the comparison worked out from them.
type PlanProfitView struct {
	// Form values, as typed.
	Sales, ProductCost, Hours, Wage, Other, Locations string
	Waste, PaidHoursCut, AddedSales                   string
	// Which gains the owner marked as needing a paid plan.
	WastePaidOnly, HoursPaidOnly, SalesPaidOnly bool

	Error     string
	Submitted bool
	Ready     bool

	Baseline         []PlanProfitStat
	Improvement      []PlanProfitStat
	ImprovementTotal string
	HasImprovement   bool
	// ImprovementFree is the improvement without a paid plan, shown when
	// some gains are marked as needing one (HasPaidOnly).
	ImprovementFree string
	HasPaidOnly     bool
	Plans           []PlanProfitRowView
	// EarlyAccess: AumKeeper is free during early access, so no plan
	// costs anything today and Aum's help is included. The Free
	// comparison is then worded as Free after early access.
	EarlyAccess bool
}

// PlanProfitStat is one labelled amount.
type PlanProfitStat struct {
	Label, Value string
	Loss         bool
}

// PlanProfitRowView is one plan's line, formatted.
type PlanProfitRowView struct {
	Name, Cost, NetChange, NetProfit string
	BreakEvenHours, BreakEvenSales   string
	ChangeLoss, NetLoss              bool
	Note                             string
	// BreakEvenHoursOver: the plan would need more paid hours cut than
	// the business pays for.
	BreakEvenHoursOver bool
}
