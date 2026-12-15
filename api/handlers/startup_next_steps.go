package handlers

import (
	"aumkeeper/internal/render"
)

// thinMargin is the gross margin (percent) below which the plan asks the
// visitor to compare prices. It is a rule of thumb, not a benchmark.
const thinMargin = 30

// Founder stages for the plan tool. An empty stage means StageIdea.
const (
	StageIdea      = "idea"
	StageLaunching = "launching"
	StageExisting  = "existing"
)

func validPlanStage(stage string) bool {
	switch stage {
	case "", StageIdea, StageLaunching, StageExisting:
		return true
	}
	return false
}

// startupNextSteps picks up to three checks for a plan, most urgent
// first. The first one is the recommended first action. The rules only
// look at the numbers the visitor entered and the stage they are at; they
// are guidance to verify, not market research, and say nothing about
// permits, tax or legal setup beyond pointing at the sources to confirm
// them with.
func startupNextSteps(capital, startup, revenue, fixed, margin int64, stage string) []render.PlanNextStep {
	cash := capital - startup
	profit := revenue*margin/100 - fixed

	lib := planStepLibrary()
	demand, pricing, costs, expense, setup, actuals := lib["demand"], lib["pricing"], lib["costs"], lib["expense"], lib["setup"], lib["actuals"]

	var steps []render.PlanNextStep
	add := func(s render.PlanNextStep) {
		for _, have := range steps {
			if have.Key == s.Key {
				return
			}
		}
		if len(steps) < 3 {
			steps = append(steps, s)
		}
	}

	switch {
	case stage == StageLaunching && profit <= 0:
		add(pricing)
		add(expense)
		add(setup)
	case stage == StageLaunching && cash < 0:
		add(expense)
		add(costs)
		add(setup)
	case stage == StageLaunching:
		// Nearly open: money for the opening and the paperwork come first.
		if startup > 0 {
			add(costs)
		}
		add(setup)
		add(demand)
		add(pricing)
	case stage == StageExisting && profit <= 0:
		add(pricing)
		add(expense)
		add(actuals)
	case stage == StageExisting && cash < 0:
		add(expense)
		add(actuals)
		add(pricing)
	case stage == StageExisting:
		add(actuals)
		if margin < thinMargin {
			add(pricing)
		}
		add(expense)
		add(pricing)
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

// planStageKeys are the checks each stage can show.
var planStageKeys = map[string][]string{
	StageIdea:      {"demand", "pricing", "costs", "expense"},
	StageLaunching: {"costs", "setup", "demand", "pricing", "expense"},
	StageExisting:  {"actuals", "pricing", "expense"},
}

// planStepByKey returns the check for key, if the stage can show it.
func planStepByKey(key, stage string) (render.PlanNextStep, bool) {
	if stage == "" {
		stage = StageIdea
	}
	for _, k := range planStageKeys[stage] {
		if k == key {
			st, ok := planStepLibrary()[key]
			return st, ok
		}
	}
	return render.PlanNextStep{}, false
}

// planStepLibrary holds every check, by key. A check's text depends only
// on its key, so a saved plan can carry the keys and rebuild the text.
func planStepLibrary() map[string]render.PlanNextStep {
	return map[string]render.PlanNextStep{
		"demand": {
			Key:      "demand",
			Evidence: render.PractitionerMethod,
			Title:    "Check that customers will pay your price",
			Why:      "Your sales figure is an estimate until someone agrees to buy at that price.",
			Do:       "Ask five likely customers if they would buy at your price, or take a small number of pre-orders or deposits.",
			Record:   "How many said yes, how many paid, and the price they were shown.",
			Field:    "revenue", FieldLabel: "Monthly sales",
		},
		"pricing": {
			Key:      "pricing",
			Evidence: render.PractitionerMethod,
			Title:    "Compare prices and costs",
			Why:      "Your margin is the share of each sale you keep after the product cost. A thin margin leaves little room for mistakes.",
			Do:       "List three competitors' prices and get your real cost per item, then check the margin again.",
			Record:   "Each competitor's price, your cost per item, and the margin you now expect.",
			Field:    "margin", FieldLabel: "Gross margin",
		},
		"costs": {
			Key:      "costs",
			Evidence: render.PractitionerMethod,
			Title:    "Get a supplier quote for your startup costs",
			Why:      "Startup costs affect how much money you need before the first sale. A supplier quote can replace an estimate.",
			Do:       "Ask two suppliers or vendors for written quotes for your equipment and first inventory.",
			Record:   "The quoted totals, any deposits, and what the quotes leave out.",
			Field:    "startup", FieldLabel: "Startup costs",
		},
		"expense": {
			Key:      "expense",
			Evidence: render.AumKeeperEstimate,
			Title:    "Review your biggest expense",
			Why:      "Your projection shows that your costs and available cash need a closer look. Start by checking the largest expense.",
			Do:       "Pick the biggest fixed or startup cost, then find a cheaper option, a later start date or a smaller first version.",
			Record:   "The expense you chose, the cheaper option, and the new monthly or startup figure.",
			Field:    "fixed", FieldLabel: "Fixed costs",
		},

		"setup": {
			Key:      "setup",
			Evidence: render.UntestedAssumption,
			Title:    "Confirm what you must register before you open",
			Why:      "Permits, tax registration and insurance can take weeks and cost money your startup budget may not include.",
			Do:       "Ask your local licensing office or a qualified adviser which permits, tax registrations and insurance apply to your business and location.",
			Record:   "Each requirement, who told you, the fee, and how long it takes.",
			Field:    "startup", FieldLabel: "Startup costs",
		},
		"actuals": {
			Key:      "actuals",
			Evidence: render.PractitionerMethod,
			Title:    "Compare this plan with your real numbers",
			Why:      "You already have sales and bills. Real figures are better than the estimates in this plan.",
			Do:       "Pull last month's actual sales, product costs and fixed costs from your records and enter them in the plan.",
			Record:   "Planned and actual sales, margin and fixed costs side by side, and the biggest gap.",
			Field:    "revenue", FieldLabel: "Monthly sales",
		},
	}
}
