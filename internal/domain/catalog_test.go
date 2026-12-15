package domain

import "testing"

// The three permanent plans (#639): one place for keys, prices, intervals
// and tiers, consistent with what Entitle grants (#730).
func TestCatalog(t *testing.T) {
	c := Catalog()
	if len(c) != 3 {
		t.Fatalf("catalog has %d plans", len(c))
	}
	want := []struct {
		key      string
		name     string
		tier     Tier
		cents    int
		interval BillingInterval
	}{
		{PlanFree, "Free", TierFree, 0, BillingMonth},
		{PlanStandard, "Intelligent", TierIntelligent, 6900, BillingMonth},
		{PlanSpecialist, "Specialist", TierSpecialist, 69000, BillingWeek},
	}
	for i, w := range want {
		p := c[i]
		if p.Key != w.key || p.Name != w.name || p.Tier != w.tier || p.Rate.UnitCents != w.cents || p.Rate.Interval != w.interval {
			t.Errorf("plan %d: %+v, want %+v", i, p, w)
		}
		// The tier a plan sells is the tier a paid subscription to it gets.
		if p.Key != PlanFree && PlanTier(p.Key) != p.Tier {
			t.Errorf("%s sells %s but entitles %s", p.Key, p.Tier, PlanTier(p.Key))
		}
	}
	// "intelligent" names the same stored plan, so nothing is migrated.
	if p, ok := PlanByKey(PlanIntelligent); !ok || p.Key != PlanStandard {
		t.Errorf("intelligent alias: %+v %v", p, ok)
	}
	// Free is a catalog entry, never an order.
	if _, ok := PlanByKey(PlanFree); ok {
		t.Error("Free must not be orderable")
	}
	// Catalog returns a copy.
	c[0].Name = "changed"
	if Catalog()[0].Name != "Free" {
		t.Error("Catalog must not expose its storage")
	}
}

func TestMonthlyCents(t *testing.T) {
	for _, c := range []struct {
		rate BillingRate
		qty  int
		want int
	}{
		{BillingRate{6900, BillingMonth}, 1, 6900},
		{BillingRate{69000, BillingWeek}, 1, 299000}, // 690 × 52 / 12
		{BillingRate{69000, BillingWeek}, 2, 598000},
		{BillingRate{50000, BillingWeek}, 3, 650000}, // legacy weekly Specialist
		{BillingRate{0, BillingMonth}, 1, 0},
	} {
		if got := c.rate.MonthlyCents(c.qty); got != c.want {
			t.Errorf("%+v × %d: %d, want %d", c.rate, c.qty, got, c.want)
		}
	}
}
