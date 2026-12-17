package render

// TargetsView is the targets page (#465).
type TargetsView struct {
	Notice, Error string
	Unavailable   bool
	// Today is the business date, YYYY-MM-DD; the form starts on it.
	Today string
	// FormOwner is the person saving, the default owner.
	FormOwner int
	Owners    []TargetOwnerOption
	Rows      []TargetRow
}

// TargetOwnerOption is a person who can own a target.
type TargetOwnerOption struct {
	ID   int
	Name string
}

// TargetRow is one target against its actual. Money is in dollars for the
// currency function; Known is false for "no data yet".
type TargetRow struct {
	ID       int
	Measure  string
	Period   string
	Owner    string
	Approved bool
	// Revised counts the recorded revisions after approval.
	Revised int

	Target, Baseline, Budget, Actual, Gap float64
	HasBaseline, HasBudget                bool
	// Known is false when no transactions were recorded in the period.
	Known bool
	// Percent is the attainment; Over is the amount past the target.
	Percent int
	Over    bool
	// Bar is Percent limited to 0..100 for the progress bar.
	Bar   int
	State string
	// HasPace is true while the target is in progress. Pace is where even
	// progress would be by today; PaceGap is how far the actual is ahead of
	// it (AheadOfPace) or behind it (#465).
	HasPace, AheadOfPace bool
	Pace, PaceGap        float64
	// StateLabel is plain words: "No data yet", "In progress", ...
	StateLabel string
	// TargetInput and BudgetInput fill the revise form, as plain amounts.
	TargetInput, BudgetInput string
}
