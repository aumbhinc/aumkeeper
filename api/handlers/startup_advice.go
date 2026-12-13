package handlers

import "aumkeeper/internal/render"

func validStartupIndustry(industry string) bool {
	switch industry {
	case "", "retail", "food", "service", "online":
		return true
	}
	return false
}

func startupAdvice(industry string, profit, openingCash int64) (render.PlanRecommendation, render.PlanRecommendation, render.PlanRecommendation, render.PlanRecommendation) {
	market := "Interview potential buyers and compare competing offers before investing."
	pricing := "Estimate direct costs, test willingness to pay and compare realized gross margin with your target."
	licensing := "Check entity registration, tax registration, zoning, insurance and applicable local business permits."
	switch industry {
	case "retail":
		market = "Measure foot traffic, repeat purchase demand and gaps in competing assortments."
		pricing = "Compare unit costs, inventory turnover, shrink and competitor prices before setting retail prices."
		licensing += " Check resale and product-specific permits."
	case "food":
		market = "Test menu demand, service speed and repeat purchases with a small pilot."
		pricing = "Include ingredient yield, packaging, waste and labor when testing menu prices."
		licensing += " Check food establishment permits, inspections and food safety requirements."
	case "service":
		market = "Interview prospective clients about recurring problems and current alternatives."
		pricing = "Estimate billable hours, utilization and delivery costs; test fixed-fee and hourly offers."
		licensing += " Check whether your profession requires a license."
	case "online":
		market = "Test search demand, landing page conversion and shipping economics before buying inventory."
		pricing = "Include fulfillment, returns, payment fees and acquisition costs in your price tests."
		licensing += " Check applicable sales tax, privacy and consumer protection obligations."
	}
	readiness := "Projected operating profit is positive; validate assumptions and maintain a cash reserve."
	if profit <= 0 {
		readiness = "Projected operating profit is not positive. Revisit sales, margin and fixed expenses before expanding."
	}
	if openingCash < 0 {
		readiness += " Available capital does not cover estimated startup expenses."
	}
	return render.PlanRecommendation{Text: market, Evidence: render.PractitionerMethod},
		render.PlanRecommendation{Text: pricing, Evidence: render.PractitionerMethod},
		render.PlanRecommendation{Text: licensing, Evidence: render.UntestedAssumption},
		render.PlanRecommendation{Text: readiness, Evidence: render.AumKeeperEstimate}
}
