package domain

import (
	"math"
	"time"
)

// Plans after the founder's decision in #730 (superseding the trial terms
// in #639): every workspace is on Free forever, the first month of
// Intelligent is included, and paid plans add to Free. Free never locks a
// business out of its own data or its manual work.

// Tier is what a workspace's plan entitles it to.
type Tier string

const (
	// TierFree: the manual business operating system, forever, at $0.
	TierFree Tier = "free"
	// TierIntelligent: Free plus Aum (the AI assistant), automation and
	// remote professional support from Aum Influencers with the owner's
	// consent ($69/month).
	TierIntelligent Tier = "intelligent"
	// TierSpecialist: Intelligent plus an on-site specialist ($690/week).
	TierSpecialist Tier = "specialist"
)

// Feature is something a paid tier adds to Free.
type Feature string

const (
	FeatureAum           Feature = "aum"            // the in-app AI assistant
	FeatureAutomation    Feature = "automation"     // automated follow-ups and routines
	FeatureRemoteSupport Feature = "remote_support" // specialist help from afar, with consent
	FeatureOnSite        Feature = "on_site"        // a specialist at the business
)

var tierFeatures = map[Tier][]Feature{
	TierFree:        nil,
	TierIntelligent: {FeatureAum, FeatureAutomation, FeatureRemoteSupport},
	TierSpecialist:  {FeatureAum, FeatureAutomation, FeatureRemoteSupport, FeatureOnSite},
}

// Features lists what a tier includes beyond Free.
func (t Tier) Features() []Feature { return append([]Feature(nil), tierFeatures[t]...) }

// Includes reports whether the tier includes f. An unknown tier includes
// nothing, so a bad value never unlocks a paid feature.
func (t Tier) Includes(f Feature) bool {
	for _, have := range tierFeatures[t] {
		if have == f {
			return true
		}
	}
	return false
}

// Where an entitlement comes from.
const (
	SourceFree        = "free"
	SourceIntro       = "intro"        // the complimentary first month
	SourcePlan        = "plan"         // a paid or agreed plan
	SourceEarlyAccess = "early_access" // EarlyAccess: everything on
)

// IntroGrantKind is the entitlement_grants kind for the first month.
const IntroGrantKind = "intelligent_intro"

// IntroGrant is a workspace's complimentary month of Intelligent. The zero
// value means it has none (for example a second business of the same
// owner).
type IntroGrant struct {
	StartsAt time.Time
	EndsAt   time.Time
}

// IntroEnds is one calendar month after start, in UTC. A day the next
// month does not have becomes its last day, so 31 January ends on the last
// day of February. The database computes the same (intelligent_intro_ends).
func IntroEnds(start time.Time) time.Time {
	s := start.UTC()
	y, m, d := s.Date()
	first := time.Date(y, m+1, 1, s.Hour(), s.Minute(), s.Second(), s.Nanosecond(), time.UTC)
	last := first.AddDate(0, 1, -1).Day()
	return time.Date(first.Year(), first.Month(), min(d, last), s.Hour(), s.Minute(), s.Second(), s.Nanosecond(), time.UTC)
}

// Active reports whether the grant covers now: from StartsAt, up to but
// not including EndsAt.
func (g IntroGrant) Active(now time.Time) bool {
	return !g.EndsAt.IsZero() && !now.Before(g.StartsAt) && now.Before(g.EndsAt)
}

// Entitlement is what a workspace may use right now, and why.
type Entitlement struct {
	Tier   Tier
	Source string
	// IntroEndsAt is when the complimentary month ends, while it is the
	// reason for the tier; zero otherwise.
	IntroEndsAt time.Time
}

// Allows reports whether the entitlement includes f.
func (e Entitlement) Allows(f Feature) bool { return e.Tier.Includes(f) }

// IntroDaysLeft is the whole days left in the complimentary month,
// rounded up (the last hours count as 1), or 0 outside it.
func (e Entitlement) IntroDaysLeft(now time.Time) int {
	if e.Source != SourceIntro || !now.Before(e.IntroEndsAt) {
		return 0
	}
	return int(math.Ceil(e.IntroEndsAt.Sub(now).Hours() / 24))
}

// PlanTier is the tier a plan key pays for. Standard is the $69/month plan
// sold before #639 and keeps its customers on the same price, now as
// Intelligent. Anything else (including "trial") pays for nothing.
func PlanTier(plan string) Tier {
	switch plan {
	case PlanStandard, PlanIntelligent:
		return TierIntelligent
	case PlanSpecialist:
		return TierSpecialist
	}
	return TierFree
}

// PlanIntelligent is the plan key for Intelligent ($69/month, #639).
const PlanIntelligent = "intelligent"

// paidTier is the tier the subscription itself pays for at now.
func (s Subscription) paidTier(now time.Time) Tier {
	switch s.Status {
	case SubActive, SubPastDue:
		return PlanTier(s.Plan)
	case SubTrialing:
		// A card subscription in Stripe's own trial (not AumKeeper's
		// sign-up trial, whose plan is "trial").
		if now.Before(s.TrialEndsAt) {
			return PlanTier(s.Plan)
		}
	}
	return TierFree
}

// Entitle decides a workspace's entitlement at now. A paid or agreed plan
// wins; otherwise the complimentary month while it lasts; otherwise Free.
// Expiry never charges anything and never changes the subscription: the
// workspace simply goes back to Free.
func Entitle(sub Subscription, intro IntroGrant, now time.Time) Entitlement {
	if t := sub.paidTier(now); t != TierFree {
		return Entitlement{Tier: t, Source: SourcePlan}
	}
	if intro.Active(now) {
		return Entitlement{Tier: TierIntelligent, Source: SourceIntro, IntroEndsAt: intro.EndsAt}
	}
	if EarlyAccess {
		return Entitlement{Tier: TierIntelligent, Source: SourceEarlyAccess}
	}
	return Entitlement{Tier: TierFree, Source: SourceFree}
}

// CustomDomainAllowed reports whether a tier includes connecting the shop
// owner's own domain (epic #1061), and whether setup is managed for them:
// Intelligent includes one domain, Specialist one with setup help, Free none.
func CustomDomainAllowed(t Tier) (allowed, managed bool) {
	switch t {
	case TierIntelligent:
		return true, false
	case TierSpecialist:
		return true, true
	}
	return false, false
}
