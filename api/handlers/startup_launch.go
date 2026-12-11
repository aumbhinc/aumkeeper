package handlers

func startupLaunchTasks(industry, startup, revenue, fixed string) []string {
	tasks := []string{
		"Budget: review estimated startup expenses of $" + startup + ".",
		"Budget: review monthly fixed expenses of $" + fixed + ".",
		"Financial targets: review monthly sales goal of $" + revenue + ".",
		"Customers: validate the target customer segment.",
		"Assets: list required equipment and compare supplier quotes.",
		"Compliance: confirm applicable permits before opening.",
	}
	switch industry {
	case "retail", "online":
		tasks = append(tasks, "Products: draft the initial assortment and supplier cost estimates.")
	case "food":
		tasks = append(tasks, "Products: draft menu items, ingredient costs and food safety procedures.")
	case "service":
		tasks = append(tasks, "Products: draft service packages, rates and delivery capacity.")
	default:
		tasks = append(tasks, "Products: define the initial offering and direct costs.")
	}
	return tasks
}
