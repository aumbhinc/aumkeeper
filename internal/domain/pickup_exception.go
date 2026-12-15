package domain

import (
	"errors"
	"time"
)

// Rules for an online pickup order that cannot be fulfilled as placed (#530):
// a proposed change the guest must approve, and a missed pickup. They are
// pure decisions; the repository stores the result in one transaction.

// DefaultNoShowGraceMinutes is how long after "ready" a pickup may wait
// before staff are asked to review it. It is the provisional standard
// until the owner sets one.
const DefaultNoShowGraceMinutes = 120

// MaxNoShowGraceMinutes bounds a configured grace period (7 days).
const MaxNoShowGraceMinutes = 7 * 24 * 60

// NoShowGrace returns the configured grace period, or the default when
// it is unset or out of range.
func NoShowGrace(minutes int) time.Duration {
	if minutes <= 0 || minutes > MaxNoShowGraceMinutes {
		minutes = DefaultNoShowGraceMinutes
	}
	return time.Duration(minutes) * time.Minute
}

// NoShowReview says what staff should do about a ready order that nobody
// collected.
type NoShowReview struct {
	// Due is true once the grace period has passed.
	Due bool
	// At is when the order became reviewable (ready time plus grace).
	At time.Time
	// StaffReview is true when prepared or perishable goods mean staff must
	// look at the order before it is declined; otherwise it may be declined
	// straight away.
	StaffReview bool
}

// ReviewNoShow decides whether a ready, uncollected order is a no-show.
// A zero readyAt is never due. Nothing is decided before the grace
// period ends, so a late guest is not penalised.
func ReviewNoShow(readyAt, now time.Time, graceMinutes int, perishableOrPrepared bool) NoShowReview {
	if readyAt.IsZero() {
		return NoShowReview{}
	}
	at := readyAt.Add(NoShowGrace(graceMinutes))
	return NoShowReview{Due: !now.Before(at), At: at, StaffReview: perishableOrPrepared}
}

// Proposal states.
const (
	ProposalOpen      = "open"
	ProposalApproved  = "approved"
	ProposalDeclined  = "declined"
	ProposalExpired   = "expired"
	ProposalWithdrawn = "withdrawn"
)

// Why a guest's answer to a proposal was refused.
var (
	ErrProposalClosed   = errors.New("this change has already been answered")
	ErrProposalStale    = errors.New("the store sent a newer change; please review it")
	ErrProposalExpired  = errors.New("this change request has expired")
	ErrProposalConsent  = errors.New("approval needs the guest's explicit consent")
	ErrProposalNotFound = errors.New("no such change request")
)

// DefaultProposalTTL is how long a guest has to answer.
const DefaultProposalTTL = 30 * time.Minute

// MaxProposalTTL bounds a configured answer window.
const MaxProposalTTL = 24 * time.Hour

// SubstitutionProposal is the latest change the store asked a guest to
// approve. Version rises each time staff revise it, so an answer to an
// earlier version can never apply to a later one.
type SubstitutionProposal struct {
	Version   int
	State     string
	ExpiresAt time.Time
	// IncreasesTotal is true when the revised total is above what the
	// guest agreed to. Such a change is never applied without approval.
	IncreasesTotal bool
}

// ProposalExpiry returns when a proposal made at now stops accepting
// answers. ttl outside (0, MaxProposalTTL] falls back to the default.
func ProposalExpiry(now time.Time, ttl time.Duration) time.Time {
	if ttl <= 0 || ttl > MaxProposalTTL {
		ttl = DefaultProposalTTL
	}
	return now.Add(ttl)
}

// Effective is the state at now: an open proposal past its expiry is
// expired even if nothing has recorded that yet.
func (p SubstitutionProposal) Effective(now time.Time) string {
	if p.State == ProposalOpen && !now.Before(p.ExpiresAt) {
		return ProposalExpired
	}
	return p.State
}

// Answer checks a guest's reply to the proposal at atVersion. It returns
// the new state or an error; a refused answer changes nothing. Expiry
// wins over a late answer, and a stale version wins over everything but
// a closed proposal, so a repeated or racing click cannot apply twice.
func (p SubstitutionProposal) Answer(atVersion int, approve, consent bool, now time.Time) (string, error) {
	switch p.Effective(now) {
	case ProposalOpen:
	case ProposalExpired:
		return ProposalExpired, ErrProposalExpired
	default:
		return p.State, ErrProposalClosed
	}
	if atVersion != p.Version {
		return p.State, ErrProposalStale
	}
	if !approve {
		return ProposalDeclined, nil
	}
	if !consent {
		return p.State, ErrProposalConsent
	}
	return ProposalApproved, nil
}
