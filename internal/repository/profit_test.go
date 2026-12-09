package repository

import "testing"

func TestProfitSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    ProfitSnapshot
		want int64
		ok   bool
	}{
		{"profit", ProfitSnapshot{RevenueCents: 10000, KnownCostCents: 7000}, 3000, true},
		{"loss", ProfitSnapshot{RevenueCents: 1000, KnownCostCents: 2000}, -1000, true},
		{"missing", ProfitSnapshot{RevenueCents: 10000, MissingOrders: 1}, 0, false},
		{"empty", ProfitSnapshot{}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tc.p.GrossProfit()
			if got != tc.want || ok != tc.ok {
				t.Fatalf("GrossProfit() = %d, %v; want %d, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}
