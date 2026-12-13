package handlers

import "testing"

func TestBelowCost(t *testing.T) {
	cases := []struct {
		name        string
		price, cost float64
		wantFlagged bool
	}{
		{"sold under cost", 4.00, 4.50, true},
		{"sold at cost", 4.50, 4.50, false},
		{"sold above cost", 5.00, 4.50, false},
		{"no cost recorded", 0.10, 0, false},
		{"a cent under cost", 4.49, 4.50, true},
	}
	for _, c := range cases {
		if got := belowCost(c.price, c.cost); got != c.wantFlagged {
			t.Errorf("%s: belowCost(%v, %v) = %v, want %v", c.name, c.price, c.cost, got, c.wantFlagged)
		}
	}
}
