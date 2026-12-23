package render

// AdminOverviewView is AumKeeper staff's page at /admin: sign-ups,
// trials, paying businesses and who needs a follow-up.
type AdminOverviewView struct {
	Error string
	// Admins is how many platform administrator addresses are configured
	// (ADMIN_EMAILS). The page shows the count, never the addresses, so a
	// change of administrator can be checked without exposing them.
	Admins int

	Tiles []AdminTile

	// Chart is new businesses per day; ChartTotal sums it.
	Chart      []AdminBar
	ChartTotal int
	ChartMax   int

	Funnel []AdminFunnelStep

	// Activation is weekly sign-up cohorts, newest first, with how many
	// reached each step. ActivationSteps names the columns.
	ActivationSteps []string
	Activation      []AdminCohortRow
	// ActivationTotal sums every cohort shown.
	ActivationTotal AdminCohortRow

	// Retention is monthly cohorts of businesses by their first in-person
	// payment, newest first; RetentionTotal sums every month, not only
	// the ones shown.
	Retention      []AdminRetentionRow
	RetentionTotal AdminRetentionRow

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

// AdminCohortRow is one week of new businesses in the activation table.
type AdminCohortRow struct {
	Week     string // e.g. "Dec 7"
	SignedUp int
	Steps    []AdminCohortCell
}

// AdminCohortCell is how many of a cohort reached one step. Pct is of the
// cohort's sign-ups; Low marks a step where most of the cohort stopped.
type AdminCohortCell struct {
	Count, Pct int
	Low        bool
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
	// Progress is "4 of 6 steps"; NextStep what to nudge them toward
	// ("" once every step is done).
	Progress, NextStep string
}

// AdminStuckRow is someone who started signing up but didn't finish.
type AdminStuckRow struct {
	Email, When, Step string
	Clicked           bool
}

// AdminRetentionRow is one month of first in-person payments and where
// those businesses stand now. Pct is Active of Started.
type AdminRetentionRow struct {
	Month                           string // e.g. "Dec 2026"
	Started, Active, PastDue, Ended int
	Pct                             int
}
