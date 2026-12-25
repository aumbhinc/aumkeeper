package repository

import "testing"

// Every way an item could already be set has a mode, and choosing that mode
// again changes nothing the owner set (#1499).
func TestSellingModes(t *testing.T) {
	for _, c := range []struct {
		name string
		p    OnlinePublishing
		mode string
	}{
		{"pickup", OnlinePublishing{Pickup: true}, SellOrder},
		{"pickup and delivery", OnlinePublishing{Pickup: true, Delivery: true}, SellOrder},
		{"quote", OnlinePublishing{Inquiry: true}, SellQuote},
		{"both", OnlinePublishing{Pickup: true, Inquiry: true}, SellOrderOrQuote},
		{"neither", OnlinePublishing{}, SellShow},
	} {
		c.p.Published, c.p.PriceCents = true, 2800
		if got := c.p.Mode(); got != c.mode {
			t.Errorf("%s: mode %q, want %q", c.name, got, c.mode)
		}
		again, ok := c.p.WithMode(c.mode)
		again.ShowOnly = false
		if !ok || again != c.p {
			t.Errorf("%s: choosing %q again gave %+v", c.name, c.mode, again)
		}
	}
	for _, bad := range []string{"", "free", "order "} {
		if _, ok := (OnlinePublishing{}).WithMode(bad); ok {
			t.Errorf("mode %q accepted", bad)
		}
	}
}
