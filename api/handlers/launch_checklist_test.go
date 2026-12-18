package handlers

import (
	"bytes"
	"strings"
	"testing"

	"aumkeeper/internal/repository"
)

// The launch checklist on /online-store lists what is left, links to where
// to do it, and flags suspicious prices without changing them.
func TestLaunchChecklistCard(t *testing.T) {
	render := func(r repository.StorefrontReadiness) string {
		t.Helper()
		var b bytes.Buffer
		if err := commercePages.ExecuteTemplate(&b, "launch_checklist", r); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	todo := render(repository.StorefrontReadiness{
		Checks: []repository.StorefrontCheck{
			{Key: "name", Label: "Store name and web address", Done: true, Required: true},
			{Key: "address", Label: "Public pickup address", Hint: "Tell customers where to collect their orders.", Href: "/online-store#store-details", Required: true},
			{Key: "logo", Label: "Store logo", Hint: "Upload your logo.", Href: "/online-store#store-branding"},
		},
		Warnings: []repository.PriceWarning{{ProductID: 7, Name: "Arizona <drink>", PriceCents: 1, Reason: "unusually low"}},
	})
	for _, want := range []string{`id="launch-checklist"`, "1 of 2 required steps done.", "Done:</strong> Store name", "To do:</strong> Public pickup address",
		`href="/online-store#store-details"`, "Recommended:</strong> Store logo", "data-price-warnings", "Arizona &lt;drink&gt;: $0.01 is unusually low",
		`href="/online-store/products#product-7"`, "Nothing has been changed"} {
		if !strings.Contains(todo, want) {
			t.Errorf("missing %q in %s", want, todo)
		}
	}
	done := render(repository.StorefrontReadiness{Checks: []repository.StorefrontCheck{{Key: "name", Label: "Store name", Done: true, Required: true}}})
	if !strings.Contains(done, "Everything customers need is in place.") || strings.Contains(done, "data-price-warnings") {
		t.Errorf("ready store: %s", done)
	}
}
