package handlers

import (
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

// A store that hasn't chosen to release uncollected orders promises nothing
// about it, at checkout or in its settings (#1556).
func TestUncollectedReleaseIsOffByDefault(t *testing.T) {
	t.Setenv("PICKUP_EXPIRY_DISABLED", "")
	p := domain.DefaultPickupRules()
	if s := checkoutRulesLine(p); strings.Contains(s, "keeps it for") {
		t.Errorf("checkout: %s", s)
	}
	if s := pickupRulesSummary(p); !strings.Contains(s, "A ready order is kept until you cancel it") {
		t.Errorf("settings: %s", s)
	}
	p.CollectDays = 3
	if s := checkoutRulesLine(p); !strings.Contains(s, "keeps it for 3 days") {
		t.Errorf("checkout, 3 days chosen: %s", s)
	}
	if s := pickupRulesSummary(p); !strings.Contains(s, "within 3 days is cancelled the same way, at least a day after we email") {
		t.Errorf("settings, 3 days chosen: %s", s)
	}
	// With automatic cancelling off, neither promises it.
	t.Setenv("PICKUP_EXPIRY_DISABLED", "true")
	if s := checkoutRulesLine(p); s != "" {
		t.Errorf("checkout, switched off: %s", s)
	}
	if s := pickupRulesSummary(p); !strings.Contains(s, "not cancelled automatically right now") || strings.Contains(s, "is cancelled") {
		t.Errorf("settings, switched off: %s", s)
	}
}
