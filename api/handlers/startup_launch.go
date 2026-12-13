package handlers

import "aumkeeper/internal/render"

func startupLaunchTasks(industry, startup, revenue, fixed string) []render.PlanRecommendation {
	tasks := []render.PlanRecommendation{
		{Text: "Budget: review estimated startup expenses of $" + startup + ".", Evidence: render.AumKeeperEstimate},
		{Text: "Budget: review monthly fixed expenses of $" + fixed + ".", Evidence: render.AumKeeperEstimate},
		{Text: "Financial targets: review monthly sales goal of $" + revenue + ".", Evidence: render.AumKeeperEstimate},
		{Text: "Customers: validate the target customer segment.", Evidence: render.PractitionerMethod},
		{Text: "Assets: list required equipment and compare supplier quotes.", Evidence: render.PractitionerMethod},
		{Text: "Compliance: confirm applicable permits before opening.", Evidence: render.UntestedAssumption},
	}
	switch industry {
	case "retail", "online":
		tasks = append(tasks, render.PlanRecommendation{Text: "Products: draft the initial assortment and supplier cost estimates.", Evidence: render.PractitionerMethod})
	case "food":
		tasks = append(tasks, render.PlanRecommendation{Text: "Products: draft menu items, ingredient costs and food safety procedures.", Evidence: render.PractitionerMethod})
	case "service":
		tasks = append(tasks, render.PlanRecommendation{Text: "Products: draft service packages, rates and delivery capacity.", Evidence: render.PractitionerMethod})
	default:
		tasks = append(tasks, render.PlanRecommendation{Text: "Products: define the initial offering and direct costs.", Evidence: render.PractitionerMethod})
	}
	return tasks
}
