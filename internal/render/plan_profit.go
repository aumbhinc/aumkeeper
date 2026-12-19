package render

// PlanProfitView is the free plan profitability calculator (#625): the
// owner's own figures as typed, and the comparison worked out from them.
type PlanProfitView struct {
	// Form values, as typed.
	Sales, ProductCost, Hours, Wage, Other, Locations string
	Waste, HoursSaved, AddedSales                     string

	Error     string
	Submitted bool
	Ready     bool

	Baseline         []PlanProfitStat
	Improvement      []PlanProfitStat
	ImprovementTotal string
	HasImprovement   bool
	Plans            []PlanProfitRowView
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
}
