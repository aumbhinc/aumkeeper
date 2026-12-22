package domain

import "testing"

func TestValidOrderService(t *testing.T) {
	for _, s := range []string{"", OrderServiceDineIn, OrderServiceTakeaway, "dine_in", "takeaway"} {
		if !ValidOrderService(s) {
			t.Errorf("ValidOrderService(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"patio", "Dine-in", "DINE_IN", " takeaway", "delivery", "online_pickup", "counter"} {
		if ValidOrderService(s) {
			t.Errorf("ValidOrderService(%q) = true, want false", s)
		}
	}
}

func TestOrderServiceLabel(t *testing.T) {
	cases := map[string]string{
		OrderServiceDineIn:   "Dine-in",
		OrderServiceTakeaway: "Takeaway",
		"":                   "",
		"patio":              "",
	}
	for in, want := range cases {
		if got := OrderServiceLabel(in); got != want {
			t.Errorf("OrderServiceLabel(%q) = %q, want %q", in, got, want)
		}
	}
}
