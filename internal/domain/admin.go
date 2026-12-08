package domain

import "time"

// AdminOverview is AumKeeper's own view of every business using it: how
// many sign up, how many are trying it, how many pay, and who needs a
// follow-up. Only AumKeeper staff (ADMIN_EMAILS) see it.
type AdminOverview struct {
	// Subscription counts across all workspaces.
	Businesses     int
	Trialing       int // trial still running
	TrialEnded     int // trial over, never paid (read-only)
	PayingCard     int // active, by card (Stripe)
	PayingInPerson int // active, paid in person
	PastDue        int
	Canceled       int
	// MonthlyCents is what active plans bring in each month.
	MonthlyCents int

	OpenOrders  int // "pay in person" orders waiting for payment
	NewFeedback int

	// Funnel is the last FunnelDays days of sign-ups.
	Funnel AdminFunnel
	// SignupsByDay counts new businesses per day, oldest first, with every
	// day present (zero days included).
	SignupsByDay []DayCount

	// Businesses, newest first.
	Recent []AdminBusiness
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
