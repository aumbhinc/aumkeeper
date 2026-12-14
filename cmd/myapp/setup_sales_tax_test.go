package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// TestSetupSalesTaxRate checks the optional sales tax rate on workspace
// setup (issue 142): a rate out of range keeps the form with what was
// typed and creates nothing; a valid rate is saved for the new business
// and used on its first sale; blank leaves the rate unset (AumKeeper never
// guesses one).
func TestSetupSalesTaxRate(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "setup_sales_tax")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	signedIn := func(email, token string) *browser {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	}
	rateOf := func(email string) (string, bool) {
		t.Helper()
		var rate string
		err := pool.QueryRow(ctx, `SELECT w.sales_tax_rate::text FROM workspaces w
			JOIN workspace_members m ON m.workspace_id = w.id JOIN users u ON u.id = m.user_id WHERE u.email = $1`, email).Scan(&rate)
		if err != nil {
			return "", false
		}
		return rate, true
	}

	owner := signedIn("taxed-owner@example.test", strings.Repeat("t", 43))
	if body := owner.page("/onboarding"); !strings.Contains(body, `id="salesTaxRate"`) || !strings.Contains(body, "never guesses") {
		t.Fatal("setup page does not offer the optional sales tax rate")
	}
	for _, bad := range []string{"31", "-1", "eight", "NaN"} {
		rec := owner.do(http.MethodPost, "/onboarding", url.Values{"fullName": {"Tara Owner"}, "businessName": {"Tax Test Shop"}, "salesTaxRate": {bad}})
		body := rec.Body.String()
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(body, "Enter a rate from 0 to 30") ||
			!strings.Contains(body, `value="`+bad+`"`) || !strings.Contains(body, `value="Tax Test Shop"`) || !strings.Contains(body, `aria-invalid="true"`) {
			t.Fatalf("rate %q: status %d; want 422 with the error and the typed values kept", bad, rec.Code)
		}
		if _, made := rateOf("taxed-owner@example.test"); made {
			t.Fatalf("rate %q created a workspace", bad)
		}
	}
	owner.expect(http.MethodPost, "/onboarding", url.Values{"fullName": {"Tara Owner"}, "businessName": {"Tax Test Shop"}, "state": {"Texas"}, "salesTaxRate": {" 8.25% "}},
		"/dashboard", "welcome", "1")
	if rate, _ := rateOf("taxed-owner@example.test"); rate != "8.250" {
		t.Fatalf("sales tax rate after setup: %q, want 8.250", rate)
	}
	if body := owner.page("/addorder"); !strings.Contains(body, `data-rate="8.25"`) {
		t.Fatal("New sale does not use the rate given at setup")
	}

	blank := signedIn("untaxed-owner@example.test", strings.Repeat("u", 43))
	blank.expect(http.MethodPost, "/onboarding", url.Values{"fullName": {"Uma Owner"}, "businessName": {"No Tax Yet"}, "salesTaxRate": {""}},
		"/dashboard", "welcome", "1")
	if rate, _ := rateOf("untaxed-owner@example.test"); rate != "0.000" {
		t.Fatalf("blank rate at setup saved %q, want 0.000 (not set)", rate)
	}
}
