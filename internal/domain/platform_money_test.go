package domain

import "testing"

// A signed-in business that uses another currency reads the plan price as
// US dollars; everyone else reads what they read before (#1343).
func TestOfferAfterForLabelsUSDollars(t *testing.T) {
	for code, price := range map[string]string{"": "$69/month", "USD": "$69/month", "NPR": "US$69/month"} {
		want := "After that, continue on Free or choose Intelligent at " + price + "."
		if got := OfferAfterFor(code); got != want {
			t.Errorf("OfferAfterFor(%q) = %q, want %q", code, got, want)
		}
	}
	if OfferAfter() != OfferAfterFor("USD") || IntelligentPrice() != "$69/month" || SpecialistPrice() != "$690/week per location" {
		t.Errorf("public wording changed: %q, %q, %q", OfferAfter(), IntelligentPrice(), SpecialistPrice())
	}
}
