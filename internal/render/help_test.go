package render

import (
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

// The help page answers ten questions, each with an anchor, and its
// plan offer is the canonical one from the plan catalog.
func TestHelpContent(t *testing.T) {
	h := Help()
	if len(h.FAQs) != 10 {
		t.Fatalf("%d questions, want the top 10", len(h.FAQs))
	}
	seen := map[string]bool{}
	for _, f := range h.FAQs {
		if f.ID == "" || seen[f.ID] || f.Question == "" || f.Answer == "" {
			t.Errorf("bad question %+v", f)
		}
		seen[f.ID] = true
		if (f.LinkHref == "") != (f.LinkLabel == "") {
			t.Errorf("%s: link needs both a label and an address", f.ID)
		}
	}
	all := ""
	for _, f := range h.FAQs {
		all += f.Answer + "\n"
	}
	for _, want := range []string{domain.OfferCopyBrief(), domain.OfferCopyNote(), "$69/month", "$690/week per location", "not available yet"} {
		if !strings.Contains(all, want) {
			t.Errorf("answers missing %q", want)
		}
	}
	for _, gone := range []string{"$169", "first year", "free trial", "paused until you subscribe", "coming soon"} {
		if strings.Contains(strings.ToLower(all), gone) {
			t.Errorf("answers still say %q", gone)
		}
	}
}
