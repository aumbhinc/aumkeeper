package render

import (
	"strings"
	"testing"
)

// The help page answers ten questions, each with an anchor, and its
// prices and trial length match the plans.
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
	for _, want := range []string{"30 days", "$69.00 if you order within 7 days", "$169.00 after that", "$69.00 a month", "coming soon"} {
		if !strings.Contains(all, want) {
			t.Errorf("answers missing %q", want)
		}
	}
}
