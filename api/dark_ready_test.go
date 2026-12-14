package api

import (
	"os"
	"strings"
	"testing"
)

// Pages that opt into the token dark mode take every dark colour from
// tokens.css. A home-made dark palette on top of the tokens is how pages
// drifted apart before (issue 147), so these pages may not bring one back.
func TestDarkReadyPagesHaveNoOwnDarkPalette(t *testing.T) {
	for _, page := range []string{"templates/tasks.html", "templates/schedule.html", "templates/audit.html", "templates/auth_check_email.html", "templates/auth_verify.html", "templates/billing.html", "templates/cash_drawer.html", "templates/customer_duplicates.html", "templates/customer_merge.html", "templates/customer_statement.html", "templates/invite_accept.html", "templates/notifications.html", "templates/order_find.html", "templates/order_timeline.html", "templates/pickup_queue.html", "templates/team.html", "templates/data.html", "templates/onboarding.html"} {
		b, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		if !strings.Contains(s, `<html lang="en" class="dark-ready">`) {
			t.Errorf("%s should opt into the token dark mode with class=\"dark-ready\"", page)
		}
		if strings.Contains(s, "prefers-color-scheme:dark") || strings.Contains(s, "prefers-color-scheme: dark") {
			t.Errorf("%s defines its own dark palette; use the tokens in %s", page, tokensFile)
		}
	}
}

// auth.css styles every signed-in page built on auth_head. Its surfaces
// must come from the tokens so those pages can switch to dark mode.
func TestAuthStylesUseTokens(t *testing.T) {
	b, err := os.ReadFile("static/css/auth.css")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(hexColor.FindAll(b, -1)); n != 0 {
		t.Errorf("auth.css has %d hard-coded colors; use the tokens in %s", n, tokensFile)
	}
}
