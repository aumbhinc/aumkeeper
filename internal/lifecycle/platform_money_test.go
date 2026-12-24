package lifecycle

import (
	"strings"
	"testing"
	"time"
)

// A business that uses another currency is told AumKeeper's prices in US
// dollars, and a US dollar business reads what it read before (#1343).
func TestPlanEmailsStateUSDollars(t *testing.T) {
	now := time.Date(2027, 1, 4, 12, 0, 0, 0, time.UTC)
	m := &TrialMailer{BaseURL: "https://app.test", Loc: time.UTC}
	for _, tc := range []struct {
		currency, price, free string
	}{
		{"", "$69", "$0"},
		{"USD", "$69", "$0"},
		{"NPR", "US$69", "US$0"},
	} {
		notice := ComposePricingNotice(PricingNotice{To: "a@example.test", BusinessName: "Shop", StartsOn: now, Currency: tc.currency}, "").Body
		bodies := map[string]string{"pricing notice": notice}
		for _, kind := range []string{KindTrialEnding, KindTrialEnded} {
			bodies[kind] = m.Compose(TrialCandidate{Kind: kind, BusinessName: "Shop", TrialEndsAt: now, Currency: tc.currency}, now).Body
			if want := "Intelligent is " + tc.price + " a month."; !strings.Contains(bodies[kind], want) {
				t.Errorf("%q %s lacks %q:\n%s", tc.currency, kind, want, bodies[kind])
			}
		}
		for _, want := range []string{"Free stays " + tc.free + ", with no time limit", "Intelligent is " + tc.price + " a month."} {
			if !strings.Contains(notice, want) {
				t.Errorf("%q notice lacks %q:\n%s", tc.currency, want, notice)
			}
		}
		for name, body := range bodies {
			if strings.Contains(body, "Rs ") || (tc.currency == "NPR" && strings.Count(body, "$") != strings.Count(body, "US$")) {
				t.Errorf("%q %s has an amount that is not labeled US$:\n%s", tc.currency, name, body)
			}
		}
	}
}
