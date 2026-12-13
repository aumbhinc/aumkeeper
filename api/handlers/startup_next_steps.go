package handlers

import (
	"aumkeeper/internal/render"
)

// thinMargin is the gross margin (percent) below which the plan asks the
// visitor to compare prices. It is a rule of thumb, not a benchmark.
const thinMargin = 30

// startupNextSteps picks up to three checks for a plan, most urgent
// first. The first one is the recommended first action. The rules only
// look at the numbers the visitor entered; they are guidance to verify,
// not market research, and say nothing about permits, tax or legal
// setup beyond pointing at the sources to confirm them with.
func startupNextSteps(capital, startup, revenue, fixed, margin int64) []render.PlanNextStep {
	cash := capital - startup
	profit := revenue*margin/100 - fixed

	demand := render.PlanNextStep{
		Evidence: render.PractitionerMethod,
		Title:    "Check that customers will pay your price",
		Why:      "Your sales figure is an estimate until someone agrees to buy at that price.",
		Do:       "Ask five likely customers if they would buy at your price, or take a small number of pre-orders or deposits.",
		Record:   "How many said yes, how many paid, and the price they were shown.",
		Field:    "revenue", FieldLabel: "Monthly sales",
	}
	pricing := render.PlanNextStep{
		Evidence: render.PractitionerMethod,
		Title:    "Compare prices and costs",
		Why:      "Your margin is the share of each sale you keep after the product cost. A thin margin leaves little room for mistakes.",
		Do:       "List three competitors' prices and get your real cost per item, then check the margin again.",
		Record:   "Each competitor's price, your cost per item, and the margin you now expect.",
		Field:    "margin", FieldLabel: "Gross margin",
	}
	costs := render.PlanNextStep{
		Evidence: render.PractitionerMethod,
		Title:    "Get a supplier quote for your startup costs",
		Why:      "Startup costs affect how much money you need before the first sale. A supplier quote can replace an estimate.",
		Do:       "Ask two suppliers or vendors for written quotes for your equipment and first inventory.",
		Record:   "The quoted totals, any deposits, and what the quotes leave out.",
		Field:    "startup", FieldLabel: "Startup costs",
	}
	expense := render.PlanNextStep{
		Evidence: render.AumKeeperEstimate,
		Title:    "Review your biggest expense",
		Why:      "Your projection shows that your costs and available cash need a closer look. Start by checking the largest expense.",
		Do:       "Pick the biggest fixed or startup cost, then find a cheaper option, a later start date or a smaller first version.",
		Record:   "The expense you chose, the cheaper option, and the new monthly or startup figure.",
		Field:    "fixed", FieldLabel: "Fixed costs",
	}

	var steps []render.PlanNextStep
	add := func(s render.PlanNextStep) {
		for _, have := range steps {
			if have.Field == s.Field {
				return
			}
		}
		if len(steps) < 3 {
			steps = append(steps, s)
		}
	}

	switch {
	case profit <= 0:
		// Losing money: the price and margin come first.
		add(pricing)
		add(expense)
		add(demand)
	case cash < 0:
		add(expense)
		add(costs)
		add(demand)
	default:
		add(demand)
		if margin < thinMargin {
			add(pricing)
		}
		if startup > 0 {
			add(costs)
		}
		add(pricing)
	}
	return steps
}
