package domain

import (
	"math"
	"time"
)

// TrialLength is how long a new workspace can use AumKeeper for free.
const TrialLength = 14 * 24 * time.Hour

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
	TrialEndsAt time.Time // zero unless the workspace has had a trial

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

// Access says what the workspace may do at now. An unknown status is
// read-only, so a bad value never gives free access.
func (s Subscription) Access(now time.Time) Access {
	switch s.Status {
	case SubActive:
		return AccessFull
	case SubPastDue:
		return AccessGrace
	case SubTrialing:
		if now.Before(s.TrialEndsAt) {
			return AccessFull
		}
	}
	return AccessReadOnly
}

// CanWrite reports whether the workspace may save changes at now.
func (s Subscription) CanWrite(now time.Time) bool {
	return s.Access(now) != AccessReadOnly
}

// TrialDaysLeft is the whole days left in a trial, rounded up (so the last
// few hours still count as 1), or 0 if the trial is over or not a trial.
func (s Subscription) TrialDaysLeft(now time.Time) int {
	if s.Status != SubTrialing || !now.Before(s.TrialEndsAt) {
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

// Billing intervals for recurring offers.
const (
	BillingMonth = "month"
	BillingWeek = "week"
)

// PlanOption is a plan a workspace can choose.
type PlanOption struct {
	Key  string
	Name string
	// MonthlyCents is the price per month, per location when PerLocation.
	MonthlyCents int
	// Interval and UnitCents describe the new recurring offer. MonthlyCents
	// remains the legacy monthly price until callers migrate explicitly.
	Interval string
	UnitCents int
	PerLocation  bool
	Summary      string
	Includes     []string
}

// Plans lists the plans, cheapest first.
var Plans = []PlanOption{
	{
		Key: PlanStandard, Name: "Standard", MonthlyCents: 6900, Interval: BillingMonth, UnitCents: 6900,
		Summary: "Run AumKeeper yourself.",
		Includes: []string{
			"Every feature, now and in the future",
			"Unlimited staff, products, customers and orders",
			"Help by email",
		},
	},
	{
		Key: PlanSpecialist, Name: "Specialist", MonthlyCents: 200000, Interval: BillingWeek, UnitCents: 50000, PerLocation: true,
		Summary: "A dedicated product specialist on site at each location.",
		Includes: []string{
			"Everything in Standard",
			"A dedicated on-site product specialist",
			"Staff training at your location",
			"Hands-on help with daily store operations",
		},
	},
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

// MonthlyTotalCents is what the plan costs per month for locations.
func (p PlanOption) MonthlyTotalCents(locations int) int {
	if !p.PerLocation || locations < 1 {
		return p.MonthlyCents
	}
	return p.MonthlyCents * locations
}

// RecurringTotalCents returns the amount charged each billing interval.
func (p PlanOption) RecurringTotalCents(locations int) int {
	if !p.PerLocation || locations < 1 {
		return p.UnitCents
	}
	return p.UnitCents * locations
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
	ContactName    string
	ContactPhone   string
	Notes          string
	Status         string
	CreatedBy      int
	CreatedByEmail string
	CreatedAt      time.Time
	MonthsPaid     int
	ActivatedAt    *time.Time
	ActivatedBy    string
}
