package render

import "strconv"

// BusinessPlanView is the free business plan tool
// (/tools/business-plan-generator). The inputs are echoed back as typed so a
// failed submit keeps them; field errors go in RenderData.Errors.
type BusinessPlanView struct {
	Idea, Industry, Location, Audience string
	// Stage is where the founder is: "idea", "launching" or "existing".
	// Empty means idea.
	Stage                                    string
	Capital, Startup, Revenue, Fixed, Margin string

	// Error is the summary shown above the form when a field is invalid.
	Error string

	// Ready is set once the plan has been calculated.
	Ready bool
	// Verdict is the one-line answer to "will this work?"; Tone is
	// good, warn or bad.
	Verdict, Tone string

	MonthlyProfit, BreakEven, FundingGap, EndingCash, AnnualProfit string
	// Loss, Short and EndsNegative flag figures shown in red; NoBreakEven
	// is set when BreakEven is a sentence rather than an amount.
	Loss, Short, EndsNegative, NoBreakEven bool

	Months []BusinessPlanMonth
	// Cases are the worst, base and best case, in that order (#466).
	Cases []BusinessPlanCase

	Market, Pricing, Licensing, Readiness PlanRecommendation
	LaunchTasks                           []PlanRecommendation
	RoadmapEvidence                       PlanEvidence

	// NextSteps are up to three prioritized checks that would make the
	// plan stronger; the first is the recommended first action.
	NextSteps []PlanNextStep
}

// PlanNextStep is one suggested check. Everything in it is derived from
// the numbers the visitor typed; none of it is stored or sent anywhere.
type PlanNextStep struct {
	// Key names the check ("demand", "pricing", ...) so a saved plan can
	// rebuild it without carrying any text or numbers.
	Key      string
	Title    string
	Evidence PlanEvidence
	// Why it matters for this plan, What to do, and Record what to write down.
	Why, Do, Record string
	// Field is the form field (without the "bp-" prefix) holding the
	// assumption to revisit once the visitor has a result.
	Field, FieldLabel string
}

// BusinessPlanMonth is one row of the 12-month projection.
type BusinessPlanMonth struct {
	Month               int
	Sales, Profit, Cash string
	LossMonth, NegCash  bool
}

// BusinessPlanCase is one column of the worst, base and best case table.
type BusinessPlanCase struct {
	Name string
	// Sales and Startup are the assumptions the case uses.
	Sales, Startup             string
	Profit, Payback, Gap, Cash string
	// Loss, Short and NegCash flag figures shown in red.
	Loss, Short, NegCash bool
}

// WholeUSD formats whole dollars with thousands separators:
// 1667 → "$1,667", -2600 → "−$2,600".
func WholeUSD(v int64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	digits := strconv.FormatInt(v, 10)
	b := make([]byte, 0, len(digits)+len(digits)/3+1)
	for i := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b = append(b, ',')
		}
		b = append(b, digits[i])
	}
	if neg {
		return "−$" + string(b)
	}
	return "$" + string(b)
}

// MarginView is the free profit margin calculator
// (/tools/profit-margin-calculator).
type MarginView struct {
	Cost, Price, Units string
	Error              string
	Ready, HasMarkup   bool
	// Submitted is true when the person sent the form, so the page shows
	// their result and not the sample one (#409).
	Submitted                              bool
	Margin, Markup, Profit, Revenue, Total float64
	UnitPrice                              float64

	// Optional target gross margin: the lowest price that reaches it,
	// rounded up to the cent, and what that price earns at the same units.
	Target                         string
	HasTarget                      bool
	TargetMargin                   float64
	MinPrice, MinMargin, MinMarkup float64
	MinProfit, MinTotal            float64

	// Handoff to the business plan generator: whole-number margin and
	// monthly sales at the target price, when they fit the generator's limits.
	CanHandoff     bool
	HandoffMargin  int
	HandoffRevenue int64
}
