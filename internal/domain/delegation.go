package domain

import (
	"regexp"
	"strings"
)

// Standing delegation (#695): the owner may let Aum carry out low-risk,
// routine actions on their own within limits the owner set. Everything
// else still goes to the owner for approval.

// Delegation decision outcomes. Only DelegationAllowed lets an action run
// without the owner; the other two send it back to the usual approval.
const (
	// DelegationAllowed: a current owner policy covers the action and its
	// amount was taken from the period's budget.
	DelegationAllowed = "allowed"
	// DelegationEscalated: the action may be fine, but the owner must
	// approve it (no policy, over a limit, expired, revoked, paused, or a
	// high-authority kind).
	DelegationEscalated = "escalated"
	// DelegationDenied: the request itself is not acceptable (wrong
	// workspace, not a member, failed static preflight, bad amount).
	DelegationDenied = "denied"
)

// Delegation budget periods.
const (
	DelegationDaily   = "day"
	DelegationWeekly  = "week"
	DelegationMonthly = "month"
)

// HighAuthorityKinds are actions no standing delegation can ever cover:
// each needs the owner's own approval every time.
var HighAuthorityKinds = []string{
	"policy_change",       // creating, widening or resuming delegation itself
	"major_spend",         // large or unusual purchases and payments
	"payroll_release",     // releasing or changing payroll
	"employment_decision", // hiring, firing, discipline, wage changes
	"legal_commitment",    // contracts, leases, terms, signatures
}

// highAuthorityRoots are matched anywhere in a kind, so near-miss names
// ("payroll_releases", "major_spend2", "x.legal_terms", "employee_fire")
// are high authority too. Deliberately broad: a false match only means the
// owner approves by hand. The same roots are in the delegation_policies
// CHECK constraint, so no path can store a policy for them.
var highAuthorityRoots = []string{"policy", "major_spend", "payroll", "employ", "legal"}

// IsHighAuthority reports whether kind always needs the owner.
func IsHighAuthority(kind string) bool {
	for _, r := range highAuthorityRoots {
		if strings.Contains(kind, r) {
			return true
		}
	}
	return false
}

var delegationKindPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}(\.[a-z0-9_]{1,47})?$`)

// ValidDelegationKind reports whether kind is a well-formed action kind
// such as "reorder" or "reorder.supplies".
func ValidDelegationKind(kind string) bool { return delegationKindPattern.MatchString(kind) }

// ValidDelegationPeriod reports whether p is a supported budget period.
func ValidDelegationPeriod(p string) bool {
	return p == DelegationDaily || p == DelegationWeekly || p == DelegationMonthly
}
