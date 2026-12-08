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
