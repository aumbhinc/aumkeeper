package domain

import (
	"testing"
	"time"
)

func TestIntroEndsIsOneCalendarMonthUTC(t *testing.T) {
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ start, want time.Time }{
		{time.Date(2026, 12, 14, 23, 5, 0, 0, time.UTC), time.Date(2027, 1, 14, 23, 5, 0, 0, time.UTC)},     // year boundary
		{time.Date(2027, 1, 31, 10, 0, 0, 0, time.UTC), time.Date(2027, 2, 28, 10, 0, 0, 0, time.UTC)},      // short month
		{time.Date(2028, 1, 31, 10, 0, 0, 0, time.UTC), time.Date(2028, 2, 29, 10, 0, 0, 0, time.UTC)},      // leap year
		{time.Date(2027, 3, 31, 0, 0, 0, 0, time.UTC), time.Date(2027, 4, 30, 0, 0, 0, 0, time.UTC)},        // 30-day month
		{time.Date(2027, 2, 28, 12, 0, 0, 0, time.UTC), time.Date(2027, 3, 28, 12, 0, 0, 0, time.UTC)},      // not month-end
		{time.Date(2027, 1, 31, 20, 0, 0, 0, chicago), time.Date(2027, 3, 1, 2, 0, 0, 0, time.UTC)},         // that is 1 Feb 02:00 UTC
		{time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC), time.Date(2027, 1, 31, 23, 59, 59, 0, time.UTC)}, // last second of a year
	} {
		if got := IntroEnds(c.start); !got.Equal(c.want) || got.Location() != time.UTC {
			t.Errorf("IntroEnds(%s) = %s, want %s", c.start, got, c.want)
		}
	}
}

func TestIntroGrantBoundaries(t *testing.T) {
	start := time.Date(2027, 1, 31, 10, 0, 0, 0, time.UTC)
	g := IntroGrant{StartsAt: start, EndsAt: IntroEnds(start)}
	for _, c := range []struct {
		at   time.Time
		want bool
	}{
		{start.Add(-time.Nanosecond), false},
		{start, true},
		{g.EndsAt.Add(-time.Nanosecond), true},
		{g.EndsAt, false}, // the month is over exactly at EndsAt
		{g.EndsAt.Add(time.Hour), false},
	} {
		if got := g.Active(c.at); got != c.want {
			t.Errorf("Active(%s) = %v, want %v", c.at, got, c.want)
		}
	}
	if (IntroGrant{}).Active(start) {
		t.Error("no grant is never active")
	}
}

func TestEntitle(t *testing.T) {
	now := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)
	intro := IntroGrant{StartsAt: now.Add(-24 * time.Hour), EndsAt: now.Add(48*time.Hour + time.Minute)}
	expired := IntroGrant{StartsAt: now.Add(-40 * 24 * time.Hour), EndsAt: now.Add(-time.Hour)}
	signupTrial := Subscription{Status: SubTrialing, Plan: "trial", TrialEndsAt: now.Add(time.Hour)}
	cases := []struct {
		name   string
		sub    Subscription
		intro  IntroGrant
		tier   Tier
		source string
		days   int
	}{
		{"new workspace in its first month", signupTrial, intro, TierIntelligent, SourceIntro, 3},
		{"first month over: Free", Subscription{Status: SubTrialing, Plan: "trial", TrialEndsAt: now.Add(-time.Hour)}, expired, TierFree, SourceFree, 0},
		{"no grant (second business): Free", signupTrial, IntroGrant{}, TierFree, SourceFree, 0},
		{"legacy Standard keeps its plan", Subscription{Status: SubActive, Plan: PlanStandard}, expired, TierIntelligent, SourcePlan, 0},
		{"Intelligent", Subscription{Status: SubActive, Plan: PlanIntelligent}, IntroGrant{}, TierIntelligent, SourcePlan, 0},
		{"paid during the first month counts as paid", Subscription{Status: SubActive, Plan: PlanIntelligent}, intro, TierIntelligent, SourcePlan, 0},
		{"Specialist", Subscription{Status: SubActive, Plan: PlanSpecialist}, IntroGrant{}, TierSpecialist, SourcePlan, 0},
		{"payment failed: still paid while Stripe retries", Subscription{Status: SubPastDue, Plan: PlanSpecialist}, IntroGrant{}, TierSpecialist, SourcePlan, 0},
		{"canceled plan: Free", Subscription{Status: SubCanceled, Plan: PlanStandard}, expired, TierFree, SourceFree, 0},
		{"Stripe's own trial of Intelligent", Subscription{Status: SubTrialing, Plan: PlanIntelligent, TrialEndsAt: now.Add(time.Hour)}, IntroGrant{}, TierIntelligent, SourcePlan, 0},
		{"unknown plan pays for nothing", Subscription{Status: SubActive, Plan: "gold"}, IntroGrant{}, TierFree, SourceFree, 0},
		{"empty", Subscription{}, IntroGrant{}, TierFree, SourceFree, 0},
	}
	for _, c := range cases {
		e := Entitle(c.sub, c.intro, now)
		if e.Tier != c.tier || e.Source != c.source || e.IntroDaysLeft(now) != c.days {
			t.Errorf("%s: got %+v (%d days), want %s/%s (%d days)", c.name, e, e.IntroDaysLeft(now), c.tier, c.source, c.days)
		}
		// Expiry never makes Free lose its manual work.
		if !c.sub.CanWrite(now) {
			t.Errorf("%s: Free must stay writable", c.name)
		}
	}
}

func TestEntitleDuringEarlyAccess(t *testing.T) {
	EarlyAccess = true
	defer func() { EarlyAccess = false }()
	now := time.Now()
	if e := Entitle(Subscription{Status: SubCanceled}, IntroGrant{}, now); e.Tier != TierIntelligent || e.Source != SourceEarlyAccess {
		t.Fatalf("early access turns everything on: %+v", e)
	}
}

func TestTierFeatures(t *testing.T) {
	for _, c := range []struct {
		tier Tier
		f    Feature
		want bool
	}{
		{TierFree, FeatureAum, false},
		{TierFree, FeatureOnSite, false},
		{TierIntelligent, FeatureAum, true},
		{TierIntelligent, FeatureAutomation, true},
		{TierIntelligent, FeatureRemoteSupport, true},
		{TierIntelligent, FeatureOnSite, false},
		{TierSpecialist, FeatureOnSite, true},
		{TierSpecialist, FeatureAum, true},
		{Tier("gold"), FeatureAum, false},
	} {
		if got := c.tier.Includes(c.f); got != c.want {
			t.Errorf("%s includes %s = %v", c.tier, c.f, got)
		}
	}
	f := TierIntelligent.Features()
	f[0] = FeatureOnSite
	if TierIntelligent.Includes(FeatureOnSite) {
		t.Error("Features must return a copy")
	}
	if PlanTier("trial") != TierFree || PlanTier(PlanStandard) != TierIntelligent || PlanTier(PlanSpecialist) != TierSpecialist {
		t.Error("plan tiers")
	}
}
