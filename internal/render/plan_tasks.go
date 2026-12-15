package render

// PlanTasksView is the page where a signed-in owner reviews the tasks from
// a business plan and confirms them (#413). Nothing is created until they do.
type PlanTasksView struct {
	// Empty is set when no plan is waiting on this device.
	Empty bool
	Error string
	Idea  string
	Stage string // "Just an idea", "Getting ready to open", "Already open for business"
	Tasks []PlanTaskRow
	// Token is the one-time key for the confirmation; Keys and StageKey
	// are sent back so a retry rebuilds the same tasks.
	Token, StageKey string
	Keys            []string
	// PricingLink is set when one task is about pricing.
	PricingLink bool
}

// PlanTaskRow is one task to be created.
type PlanTaskRow struct {
	Title           string
	Evidence        PlanEvidence
	Why, Do, Record string
	First           bool
}
