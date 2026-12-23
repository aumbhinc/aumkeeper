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

// An online pickup order keeps service "" but shows as takeaway (#1156);
// only that combination changes, nothing else.
func TestOrderServiceDisplay(t *testing.T) {
	cases := []struct{ channel, service, want string }{
		{OrderChannelOnlinePickup, "", "Takeaway (online pickup)"},
		{OrderChannelOnlinePickup, OrderServiceTakeaway, "Takeaway"},
		{OrderChannelOnlinePickup, OrderServiceDineIn, "Dine-in"},
		{OrderChannelCounter, "", ""},
		{OrderChannelCounter, OrderServiceDineIn, "Dine-in"},
		{OrderChannelCounter, OrderServiceTakeaway, "Takeaway"},
		{"", "", ""},
	}
	for _, c := range cases {
		if got := OrderServiceDisplay(c.channel, c.service); got != c.want {
			t.Errorf("OrderServiceDisplay(%q, %q) = %q, want %q", c.channel, c.service, got, c.want)
		}
	}
}
