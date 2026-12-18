package domain

import "time"

// Target measures: figures the executive report already computes from
// recorded transactions (#465).
const (
	TargetSales     = "sales"     // net sales, excluding tax
	TargetCollected = "collected" // payments received less refunds
)

// Target statuses.
const (
	TargetDraft    = "draft"
	TargetApproved = "approved"
)

// TargetMeasureLabel is the plain name of a measure, or "" if unknown.
func TargetMeasureLabel(m string) string {
	switch m {
	case TargetSales:
		return "Net sales"
	case TargetCollected:
		return "Net collections"
	}
	return ""
}

// Target is a number an owner wants a measure to reach over a period
// (PeriodStart and PeriodEnd are inclusive dates). Money is in cents.
// The actual is never stored on it.
type Target struct {
	ID          int
	WorkspaceID int
	Measure     string
	// BaselineCents is where the measure stood before, if the owner said.
	BaselineCents *int64
	TargetCents   int64
	// BudgetCents is what the owner is willing to spend to reach it.
	BudgetCents *int64
	PeriodStart time.Time
	PeriodEnd   time.Time
	OwnerUserID int
	OwnerName   string
	Status      string
	ApprovedBy  int
	ApprovedAt  *time.Time
	Revisions   int
	UpdatedAt   time.Time
}

// Approved reports whether the owner has approved the target.
func (t Target) Approved() bool { return t.Status == TargetApproved }

// TargetActual is a measure's recorded figure for a period. Known is false
// when nothing was recorded in the period, which is different from zero.
type TargetActual struct {
	Cents int64
	Known bool
}

// TargetProgress is a target against its actual.
type TargetProgress struct {
	Target Target
	Actual TargetActual
	// Percent is the attainment rounded to a whole percent; GapCents is
	// what is left to reach the target (negative once it is passed).
	// Both are meaningless when Actual.Known is false.
	Percent  int
	GapCents int64
	// State is "nodata", "upcoming", "inprogress", "reached" or "missed".
	State string
	// PaceCents is where the actual would be by today if progress were
	// even across the period, counting today as a full day. It is set only
	// while the target is in progress; AheadOfPace says whether the actual
	// has reached it (#465).
	PaceCents   int64
	AheadOfPace bool
}
