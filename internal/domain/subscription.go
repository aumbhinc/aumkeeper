package domain

import (
	"math"
	"time"
)

// TrialLength is how long a new workspace can use AumKeeper for free: one
// month.
const TrialLength = 30 * 24 * time.Hour

// Subscription statuses. They match Stripe's names so billing can copy
// Stripe's status straight across.
const (
	SubTrialing = "trialing" // free trial, until TrialEndsAt
	SubActive   = "active"   // paying
	SubPastDue  = "past_due" // a payment failed; Stripe is retrying
	SubCanceled = "canceled" // ended; the workspace is read-only
)

// Subscription is a workspace's plan and billing state.
type Subscription struct {
	Status      string
	Plan        string
	TrialEndsAt time.Time   // zero unless the workspace has had a trial
	Rate        BillingRate // terms of the existing subscription

	// Locations is how many locations the plan covers (Specialist is
	// priced per location); 1 for Standard.
	Locations int
	// PaymentMethod is PayByCard (Stripe) or PayInPerson.
	PaymentMethod string
	// PaidThrough is the last day an in-person plan is paid for (midnight
	// UTC), or nil for card plans.
	PaidThrough *time.Time

	// Stripe IDs; empty until the workspace starts checkout.
	StripeCustomerID     string
	StripeSubscriptionID string
}

// Access is what a workspace may do right now.
type Access int

const (
	// AccessFull: everything works.
	AccessFull Access = iota
	// AccessGrace: everything works, but a payment needs attention.
	AccessGrace
	// AccessReadOnly: pages load, but nothing can be saved.
	AccessReadOnly
)

// Access says what the workspace may do at now. Free is forever (#730):
// when a trial, the complimentary month or a paid plan ends, the workspace
// goes back to Free and keeps saving its manual work. Paid features are
// decided separately, by Entitle. Only a failed payment is flagged.
// AccessReadOnly is kept for callers but no status leads to it any more.
func (s Subscription) Access(now time.Time) Access {
	if s.Status == SubPastDue {
		return AccessGrace
	}
	return AccessFull
}

// CanWrite reports whether the workspace may save changes at now.
func (s Subscription) CanWrite(now time.Time) bool {
	return s.Access(now) != AccessReadOnly
}

// CardSubscriptionOpen reports whether Stripe still manages this workspace's plan.
func (s Subscription) CardSubscriptionOpen() bool {
	return s.PaymentMethod == PayByCard && s.StripeSubscriptionID != "" &&
		(s.Status == SubTrialing || s.Status == SubActive || s.Status == SubPastDue)
}

// TrialDaysLeft is the whole days left in a trial, rounded up (so the last
// few hours still count as 1), or 0 if the trial is over or not a trial.
func (s Subscription) TrialDaysLeft(now time.Time) int {
	if EarlyAccess || s.Status != SubTrialing || !now.Before(s.TrialEndsAt) {
		return 0
	}
	return int(math.Ceil(s.TrialEndsAt.Sub(now).Hours() / 24))
}

// Payment methods.
const (
	PayByCard   = "card"
	PayInPerson = "in_person"
)

// InPersonGrace is how long an in-person plan keeps working, past due,
// after the last paid day before it ends.
const InPersonGrace = 14 * 24 * time.Hour

// Plan keys.
const (
	PlanStandard   = "standard"
	PlanSpecialist = "specialist"
)

// MaxLocations is the most locations one plan can cover.
const MaxLocations = 500

type BillingInterval string

const (
	BillingMonth BillingInterval = "month"
	BillingWeek  BillingInterval = "week"
)

// BillingRate is the recurring price in USD cents for one billable unit.
type BillingRate struct {
	UnitCents int
	Interval  BillingInterval
}

func (r BillingRate) TotalCents(quantity int) int {
	return r.UnitCents * max(1, quantity)
}

// LegacySpecialistRate applies to Specialist plans sold before weekly pricing.
func LegacySpecialistRate() BillingRate {
	return BillingRate{UnitCents: 200000, Interval: BillingMonth}
}

// PlanOption is a plan a workspace can choose.
type PlanOption struct {
	Key         string
	Name        string
	Rate        BillingRate
	PerLocation bool
	Summary     string
	Includes    []string
}

// Plans lists the plans, cheapest first.
var Plans = []PlanOption{
	{
		Key: PlanStandard, Name: "Standard", Rate: BillingRate{UnitCents: 6900, Interval: BillingMonth},
		Summary: "Run AumKeeper yourself.",
		Includes: []string{
			"Unlimited staff, products, customers and orders",
			"Staff tasks with issue tracking and progress",
			"Help by email",
		},
	},
	{
		Key: PlanSpecialist, Name: "Specialist", Rate: BillingRate{UnitCents: 50000, Interval: BillingWeek}, PerLocation: true,
		Summary: "A dedicated product specialist on site at each location.",
		Includes: []string{
			"Everything in Standard",
			"A dedicated on-site product specialist",
			"Staff training at your location",
			"Hands-on help with daily store operations",
		},
	},
}

// First year of Standard: a business that never paid before pays one
// start fee, in person, for its first LaunchOfferMonths. The fee is
// FirstYearFeeCents, or SignupFeeCents when the order is placed within
// SignupPriceWindow of creating the business. After that year it renews at
// Standard's normal monthly price.
const (
	FirstYearFeeCents = 16900
	SignupFeeCents    = 6900
	SignupPriceWindow = 7 * 24 * time.Hour
	LaunchOfferMonths = 12
)

// FirstYearFee is the start fee for an order placed at `at` by a business
// created at `created`.
func FirstYearFee(created, at time.Time) int {
	if at.Before(created.Add(SignupPriceWindow)) {
		return SignupFeeCents
	}
	return FirstYearFeeCents
}

// LaunchOffer is whether a workspace can order its first year now, and at
// what price.
type LaunchOffer struct {
	Eligible bool // never paid and no first-year order already open or paid
	FeeCents int  // the start fee if ordered now
	// SignupPriceEnds is when the sign-up price ends (zero once it has).
	SignupPriceEnds time.Time
}

// SpecialistComingSoon keeps the Specialist plan on show as "Coming soon",
// with no price, and refuses orders and checkouts for it.
var SpecialistComingSoon = true

// Available reports whether the plan can be ordered or bought now.
func (p PlanOption) Available() bool {
	return !(p.Key == PlanSpecialist && SpecialistComingSoon)
}

// PlanByKey returns a plan by its key.
func PlanByKey(key string) (PlanOption, bool) {
	for _, p := range Plans {
		if p.Key == key {
			return p, true
		}
	}
	return PlanOption{}, false
}

// TotalCents is what the plan costs each billing period for locations.
func (p PlanOption) TotalCents(locations int) int {
	if !p.PerLocation {
		return p.Rate.UnitCents
	}
	return p.Rate.TotalCents(locations)
}

// Plan order statuses.
const (
	OrderPending   = "pending"
	OrderActivated = "activated"
	OrderCancelled = "cancelled"
)

// PlanOrder is a request for a plan that is paid in person. Someone at
// AumKeeper confirms the payment and activates it.
type PlanOrder struct {
	ID             int
	WorkspaceID    int
	WorkspaceName  string // filled by list queries
	Plan           string
	Locations      int
	Rate           BillingRate // terms quoted when the order was placed
	ContactName    string
	ContactPhone   string
	Notes          string
	Status         string
	CreatedBy      int
	CreatedByEmail string
	CreatedAt      time.Time
	PeriodsPaid    int
	ActivatedAt    *time.Time
	ActivatedBy    string

	// LaunchOffer orders cost StartFeeCents once and, when activated,
	// cover LaunchOfferMonths whatever periods the admin enters.
	LaunchOffer   bool
	StartFeeCents int
}
