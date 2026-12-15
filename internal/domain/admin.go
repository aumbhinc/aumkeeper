package domain

import "time"

// AdminOverview is AumKeeper's own view of every business using it: how
// many sign up, how many are trying it, how many pay, and who needs a
// follow-up. Only AumKeeper staff (ADMIN_EMAILS) see it.
type AdminOverview struct {
	// Subscription counts across all workspaces.
	Businesses int
	Trialing   int // trial still running
	TrialEnded int // trial over, never paid: on Free (#730)
	// Free counts businesses on Free that are not in a trial: trial
	// ended, or a plan canceled. Mission 100 counts paying businesses
	// only, so Free is tracked apart from them (#639).
	Free int
	// Statuses are effective ones: an in-person plan whose paid days are
	// over counts as past due, then canceled, as it does for access.
	PayingCard     int // active, by card (Stripe)
	PayingInPerson int // active, paid in person
	PastDue        int
	Canceled       int
	// MonthlyCents is normalized monthly recurring revenue from active
	// plans; weekly terms count as 52 / 12 weeks a month.
	MonthlyCents int
	// AtRiskCents is normalized monthly revenue from past-due plans: it is
	// not in MonthlyCents and is lost if they don't pay.
	AtRiskCents int
	// PaidLocations is the locations covered by active plans.
	PaidLocations int

	OpenOrders  int // "pay in person" orders waiting for payment
	NewFeedback int

	// Funnel is the last FunnelDays days of sign-ups.
	Funnel AdminFunnel
	// SignupsByDay counts new businesses per day, oldest first, with every
	// day present (zero days included).
	SignupsByDay []DayCount

	// Businesses, newest first.
	Recent []AdminBusiness
	// Activation is weekly sign-up cohorts, oldest first, with every week
	// present.
	Activation []ActivationCohort
	// PaidCohorts groups businesses by the month of their first in-person
	// payment, oldest first, with where each stands now. Months with no
	// first payments are left out.
	PaidCohorts []PaidCohort
	// Stuck lists people who asked for a sign-in link in the funnel window
	// but haven't set up a business: they never clicked the link, or
	// clicked it and stopped at setup. Newest first.
	Stuck []AdminStuckUser
}

// FunnelDays is the window for the funnel, the sign-up chart and the
// stuck list.
const FunnelDays = 30

// AdminFunnel: people who asked for a sign-in link, clicked it, and set up
// a business. People who joined someone else's business by invitation
// aren't counted.
type AdminFunnel struct {
	Requested, Verified, SetUp int
}

// DayCount is a count for one calendar day.
type DayCount struct {
	Day   time.Time
	Count int
}

// AdminBusiness is one workspace with its plan and how much it's used.
type AdminBusiness struct {
	ID         int
	Name       string
	Industry   string
	TeamSize   string
	State      string
	OwnerEmail string
	CreatedAt  time.Time
	Sub        Subscription

	Members, Staff, Products, Customers, Orders int
	LastOrderAt                                 *time.Time
	Activation                                  Activation
}

// AdminStuckUser is someone who started signing up but hasn't finished.
type AdminStuckUser struct {
	Email     string
	CreatedAt time.Time
	Verified  bool // clicked the sign-in link
}

// Stage is where a business is: "trial", "trial_ended", "paying",
// "past_due" or "canceled".
func (b AdminBusiness) Stage(now time.Time) string {
	switch b.Sub.Status {
	case SubActive:
		return "paying"
	case SubPastDue:
		return "past_due"
	case SubTrialing:
		if now.Before(b.Sub.TrialEndsAt) {
			return "trial"
		}
		return "trial_ended"
	}
	return "canceled"
}

// Activation steps a new business takes after setting up, in order. They
// are read from the business's own records (first staff member, first
// assigned task, …), so nothing is tracked or sent to third parties.
const (
	StepStaff = iota
	StepTask
	StepRated
	StepProduct
	StepOrder
	StepPaid
	ActivationStepCount
)

// ActivationLabels names each step for the admin page.
var ActivationLabels = [ActivationStepCount]string{
	"Added staff", "Assigned a task", "Rated a task", "Added a product", "Took an order", "Paid",
}

// ActivationNext is what to nudge a business toward when it stops at a step.
var ActivationNext = [ActivationStepCount]string{
	"Add staff", "Assign a task", "Rate a finished task", "Add a product", "Take an order", "Choose a plan",
}

// Activation is which steps one business has reached.
type Activation [ActivationStepCount]bool

// Done counts the steps reached.
func (a Activation) Done() int {
	n := 0
	for _, ok := range a {
		if ok {
			n++
		}
	}
	return n
}

// Next returns the first step not reached, and false when all are done.
func (a Activation) Next() (int, bool) {
	for i, ok := range a {
		if !ok {
			return i, true
		}
	}
	return 0, false
}

// ActivationWeeks is how many weekly sign-up cohorts the admin page shows.
const ActivationWeeks = 8

// ActivationCohort is the businesses set up in one week (starting Monday)
// and how many of them have reached each step so far.
type ActivationCohort struct {
	WeekStart time.Time
	SignedUp  int
	Reached   [ActivationStepCount]int
}

// PaidCohort is the businesses whose first in-person payment (an activated
// plan order) fell in one month, and where their plans stand now.
// Started = Active + PastDue + Ended.
type PaidCohort struct {
	Month   time.Time // first day of the month
	Started int
	Active  int // paying now (in person, or since moved to card)
	PastDue int // paid days over, within the grace period
	Ended   int // plan has ended
}
