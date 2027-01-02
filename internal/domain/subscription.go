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
	Tier        Tier
	Rate        BillingRate
	PerLocation bool
	Summary     string
	Includes    []string
}

// RemoteSupportLine is the one wording for remote support wherever a plan
// lists it (#730, founder wording 20 Dec 2026, #1196; issued notices keep
// theirs). Never offered on demand: the owner asks, agrees to it, and it
// depends on an Aum Influencer being free.
const RemoteSupportLine = "Remote professional support from Aum Influencers, by request, with the owner's consent and subject to availability"

// The three permanent plans (#639, #730) are Free, Intelligent and
// Specialist. Free is every workspace's plan when it pays for nothing, so
// it is not ordered; Plans lists what can be ordered, cheapest first.
//
// Intelligent keeps the stored key "standard": it is the same $69/month
// plan existing customers bought, so no agreement is migrated or repriced.
// "intelligent" is accepted as another name for it (PlanByKey).
var Plans = []PlanOption{
	{
		Key: PlanStandard, Name: "Intelligent", Tier: TierIntelligent, Rate: BillingRate{UnitCents: 6900, Interval: BillingMonth},
		Summary: "Free, plus Aum, the AI assistant that drafts work for you to approve.",
		Includes: []string{
			"Everything in Free",
			"Aum drafts sales, supplier invoices and products for you to check",
			"Help by email",
			RemoteSupportLine,
		},
	},
	{
		Key: PlanSpecialist, Name: "Specialist", Tier: TierSpecialist, Rate: BillingRate{UnitCents: 69000, Interval: BillingWeek}, PerLocation: true,
		Summary: "A dedicated product specialist on site at each location.",
		Includes: []string{
			"Everything in Intelligent",
			"A dedicated on-site product specialist",
			"Staff training at your location",
			"Hands-on help with daily store operations",
		},
	},
}

// PlanFree is the key for Free. Free is never stored on a subscription:
// a workspace with no active plan is on Free (Entitle).
const PlanFree = "free"

// FreePlan describes Free for the catalog: $0, forever, manual.
var FreePlan = PlanOption{
	Key: PlanFree, Name: "Free", Tier: TierFree, Rate: BillingRate{UnitCents: 0, Interval: BillingMonth},
	Summary: "Run your business yourself, on desktop and phone, free forever.",
	Includes: []string{
		"Unlimited staff, products, customers and orders",
		"Staff tasks with issue tracking and progress",
		"Your data stays yours, with nothing locked when a plan ends",
	},
}

// Catalog lists all three permanent plans in order: Free, Intelligent,
// Specialist. It is the one place prices, intervals and tiers are set.
func Catalog() []PlanOption {
	return append([]PlanOption{FreePlan}, Plans...)
}

// MonthlyCents normalizes a recurring price to a month: weekly terms count
// 52 / 12 weeks a month, rounded to the nearest cent (#639).
func (r BillingRate) MonthlyCents(quantity int) int {
	total := r.TotalCents(quantity)
	if r.Interval == BillingWeek {
		return int(math.Round(float64(total) * 52 / 12))
	}
	return total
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
// with no price, and refuses orders and checkouts for it. Off since the
// founder opened Specialist at $690/week per location, paid in person
// (16 Dec 2026, #690); set it back to true to pause new Specialist orders.
var SpecialistComingSoon = false

// Available reports whether the plan can be ordered or bought now.
func (p PlanOption) Available() bool {
	return !(p.Key == PlanSpecialist && SpecialistComingSoon)
}

// PlanByKey returns an orderable plan by its key. "intelligent" is the
// same plan as "standard" and returns it, so whatever is stored stays
// "standard". Free is not orderable and is not returned.
func PlanByKey(key string) (PlanOption, bool) {
	if key == PlanIntelligent {
		key = PlanStandard
	}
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
	ID            int
	WorkspaceID   int
	WorkspaceName string // filled by list queries
	// WorkspaceCurrency is the business's currency code, filled by the same
	// queries. The order is in US dollars whatever it says; it only decides
	// whether they are labeled "US$" (#1343).
	WorkspaceCurrency string
	Plan              string
	Locations         int
	Rate              BillingRate // terms quoted when the order was placed
	ContactName       string
	ContactPhone      string
	Notes             string
	Status            string
	CreatedBy         int
	CreatedByEmail    string
	CreatedAt         time.Time
	PeriodsPaid       int
	// PeriodsDue is the billing periods the order's payments are for,
	// fixed by its first payment (0 until then; #938).
	PeriodsDue int
	// FullRefund is what a full refund would do (FullRefundRestores and so
	// on), as Orders reads it. It only applies to an activated order.
	FullRefund  string
	ActivatedAt *time.Time
	ActivatedBy string

	// LaunchOffer orders cost StartFeeCents once and, when activated,
	// cover LaunchOfferMonths whatever periods the admin enters.
	LaunchOffer   bool
	StartFeeCents int
}
