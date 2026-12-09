package domain

import "testing"

func TestRecurringOffer(t *testing.T) {
	for _, tc := range []struct {
		key string
		interval string
		locations int
		want int
	}{
		{PlanStandard, BillingMonth, 1, 6900},
		{PlanStandard, BillingMonth, 5, 6900},
		{PlanSpecialist, BillingWeek, 1, 50000},
		{PlanSpecialist, BillingWeek, 3, 150000},
		{PlanSpecialist, BillingWeek, MaxLocations, 25000000},
	} {
		p, ok := PlanByKey(tc.key)
		if !ok || p.Interval != tc.interval || p.RecurringTotalCents(tc.locations) != tc.want {
			t.Errorf("offer %s locations %d: got %s %d, want %s %d", tc.key, tc.locations, p.Interval, p.RecurringTotalCents(tc.locations), tc.interval, tc.want)
		}
	}
}
