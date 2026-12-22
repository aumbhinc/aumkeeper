package handlers

import (
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

// Once early access ends, the website helper describes plans as the public
// pricing cards do: no remote support line, which public pages must not
// offer (#731, #1292), and every other listed feature still there.
func TestPublicFactsPlansMatchPublicCards(t *testing.T) {
	defer func(v bool) { domain.EarlyAccess = v }(domain.EarlyAccess)
	domain.EarlyAccess = false
	facts := PublicFacts("help@example.test")
	if strings.Contains(facts, domain.RemoteSupportLine) {
		t.Errorf("the helper is told a plan includes %q", domain.RemoteSupportLine)
	}
	for _, p := range domain.Plans {
		if p.Tier == domain.TierSpecialist {
			continue
		}
		for _, line := range domain.PublicPlanIncludes(p) {
			if !strings.Contains(facts, line) {
				t.Errorf("%s: helper lacks %q", p.Name, line)
			}
		}
	}
}
