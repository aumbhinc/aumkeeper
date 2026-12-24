package domain

import "testing"

func TestCostBeforeChange(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
		ok   bool
	}{
		{"Cost $1.00 → $1.10", 100, true},
		{"Cost $1,200.05 → $1,250.00", 120005, true},
		{"Cost $0.00 → $3.50", 0, true},
		{"Cost $2.40 → $2.55 from a delivery of 48 (average with 12 on hand)", 240, true},
		{"Price $1.00 → $1.10", 0, false},
		{"Cost changed", 0, false},
		{"Cost $1 → $2", 0, false},
		{"", 0, false},
	} {
		got, ok := CostBeforeChange(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("CostBeforeChange(%q) = %d, %v; want %d, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
