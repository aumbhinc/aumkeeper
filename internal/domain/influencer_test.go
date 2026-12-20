package domain

import "testing"

// The Aum Influencer rename (#1196) changes how the person is named, never
// the Specialist plan: its stored key, tier, name, price, interval and
// per-location billing must stay exactly as customers and records have them.
func TestInfluencerRenameLeavesSpecialistPlanUnchanged(t *testing.T) {
	if PlanSpecialist != "specialist" {
		t.Fatalf("PlanSpecialist = %q, want the stored value %q", PlanSpecialist, "specialist")
	}
	if TierSpecialist != "specialist" {
		t.Fatalf("TierSpecialist = %q, want %q", TierSpecialist, "specialist")
	}
	p, ok := PlanByKey("specialist")
	if !ok {
		t.Fatal(`PlanByKey("specialist") not found`)
	}
	if p.Name != "Specialist" || p.Tier != TierSpecialist {
		t.Fatalf("plan = %q tier %q, want Specialist / specialist", p.Name, p.Tier)
	}
	if p.Rate.UnitCents != 69000 || p.Rate.Interval != BillingWeek || !p.PerLocation {
		t.Fatalf("Specialist rate = %+v per-location %v, want $690/week per location", p.Rate, p.PerLocation)
	}
	if !TierSpecialist.Includes(FeatureOnSite) || !TierSpecialist.Includes(FeatureRemoteSupport) {
		t.Fatal("Specialist entitlements changed")
	}
	if _, ok := PlanByKey("influencer"); ok {
		t.Fatal(`"influencer" must not be a plan key: the rename does not touch billing`)
	}
}

func TestInfluencerTerminology(t *testing.T) {
	if InfluencerName != "Aum Influencer" || InfluencerPlural != "Aum Influencers" {
		t.Fatalf("names = %q / %q", InfluencerName, InfluencerPlural)
	}
	if InfluencerTagline != "Influence through value creation." {
		t.Fatalf("tagline = %q", InfluencerTagline)
	}
}
