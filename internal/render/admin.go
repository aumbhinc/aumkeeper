package render

// AdminOverviewView is AumKeeper staff's page at /admin: sign-ups,
// trials, paying businesses and who needs a follow-up.
type AdminOverviewView struct {
	Error string

	Tiles []AdminTile

	// Chart is new businesses per day; ChartTotal sums it.
	Chart      []AdminBar
	ChartTotal int
	ChartMax   int

	Funnel []AdminFunnelStep

	TrialsEnding []AdminBusinessRow
	Filters      []AdminFilter
	Businesses   []AdminBusinessRow
	// Truncated is set when only the newest businesses are listed.
	Truncated bool

	Stuck []AdminStuckRow
	// StuckEmails is every stuck email, comma-separated, for copying.
	StuckEmails string
}

// AdminTile is one number at the top of the page. Href is optional.
type AdminTile struct {
	Label, Value, Note, Href string
	Alert                    bool
}

// AdminBar is one day in the sign-up chart. Pct is its height (0-100).
type AdminBar struct {
	Label string
	Count int
	Pct   int
	Today bool
}

// AdminFunnelStep is one step of the sign-up funnel. Pct is of the first step.
type AdminFunnelStep struct {
	Label, Note string
	Count, Pct  int
}

// AdminFilter is a chip above the business list (filtered in the page).
type AdminFilter struct {
	Key, Label string
	Count      int
}

// AdminBusinessRow is one business in the admin list.
type AdminBusinessRow struct {
	Name, Owner, About string
	SignedUp           string
	Stage, StageLabel  string
	Plan               string // e.g. "Trial · 3 days left", "Standard · card"
	Usage              string // e.g. "3 staff · 12 products · 9 orders"
	LastOrder          string
	Idle               bool // nothing added yet
}

// AdminStuckRow is someone who started signing up but didn't finish.
type AdminStuckRow struct {
	Email, When, Step string
	Clicked           bool
}
