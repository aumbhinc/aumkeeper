package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// A new workspace gets a one-month (30-day) trial. When the trial ends (or the plan is
// canceled) pages still load but nothing can be saved; active and past-due
// plans can save.
func TestTrialAndReadOnly(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_subscription")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repos := repository.New(pool)
	mailer := &captureMailer{}
	onboarding := services.NewOnboardingService(repository.NewAccountRepository(repos), mailer)
	staffSvc := services.NewStaffService(repository.NewStaffRepository(repos))
	r := render.NewRenderer(loadTemplates(t), false)

	mux := http.NewServeMux()
	auth := handlers.NewOnboardingHandler(r, onboarding, "https://app.test", false)
	mux.Handle("/auth/", auth)
	mux.Handle("/onboarding", auth)
	protect := func(h http.Handler) http.Handler {
		return handlers.RequireWorkspace(onboarding, handlers.RequireWritable(h))
	}
	mux.Handle("/dashboard", protect(handlers.NewDashboardHandler(r)))
	mux.Handle("/staffs", protect(handlers.NewStaffsHandler(r, staffSvc)))
	mux.Handle("/addstaff", protect(handlers.NewAddStaffHandler(r, staffSvc)))

	do := func(cookie *http.Cookie, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Sign up and create a workspace.
	do(nil, http.MethodPost, "/auth/start", url.Values{"email": {"trial@example.com"}})
	body := mailer.sent[len(mailer.sent)-1].Body
	token := strings.Fields(body[strings.Index(body, "?token=")+len("?token="):])[0]
	var cookie *http.Cookie
	for _, c := range do(nil, http.MethodPost, "/auth/verify", url.Values{"token": {token}}).Result().Cookies() {
		if c.Name == handlers.SessionCookie {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("no session cookie")
	}
	do(cookie, http.MethodPost, "/onboarding", url.Values{
		"fullName": {"Pat Owner"}, "businessName": {"Trial Co"},
		"industry": {"Retail"}, "teamSize": {"Just me"}, "state": {"Ohio"},
	})

	var status string
	var days float64
	if err := pool.QueryRow(ctx,
		`SELECT status, EXTRACT(EPOCH FROM trial_ends_at - NOW()) / 86400 FROM subscriptions`,
	).Scan(&status, &days); err != nil {
		t.Fatal(err)
	}
	if status != "trialing" || days < 13.9 || days > 14.01 {
		t.Fatalf("new workspace: status %q, %.2f trial days", status, days)
	}
	if !strings.Contains(do(cookie, http.MethodGet, "/dashboard", nil).Body.String(), "Free trial: 30 days left.") {
		t.Error("dashboard should show the trial")
	}

	addStaff := func(email string) string {
		t.Helper()
		return do(cookie, http.MethodPost, "/addstaff", url.Values{
			"firstName": {"Sam"}, "lastName": {"Lee"}, "role": {"Clerk"},
			"email": {email}, "phoneNumber": {"555-123-4567"},
		}).Header().Get("Location")
	}
	staffCount := func() (n int) {
		pool.QueryRow(ctx, "SELECT count(*) FROM staff").Scan(&n)
		return n
	}
	setSub := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, "UPDATE subscriptions SET "+sql); err != nil {
			t.Fatal(err)
		}
	}

	// During the trial, saving works.
	if loc := addStaff("a@example.com"); strings.Contains(loc, "plan=ended") || staffCount() != 1 {
		t.Fatalf("trial save blocked: %q", loc)
	}

	// Trial over: reads work, saves are blocked and explained.
	setSub("trial_ends_at = NOW() - INTERVAL '1 minute'")
	if loc := addStaff("b@example.com"); loc != "/dashboard?plan=ended" || staffCount() != 1 {
		t.Fatalf("expired trial: redirect %q, staff %d", loc, staffCount())
	}
	if rec := do(cookie, http.MethodGet, "/staffs", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Sam Lee") {
		t.Errorf("expired trial should still show staff: %d", rec.Code)
	}
	if rec := do(cookie, http.MethodGet, "/addstaff", nil); rec.Code != http.StatusOK {
		t.Errorf("expired trial GET /addstaff: %d", rec.Code)
	}
	dash := do(cookie, http.MethodGet, "/dashboard?plan=ended", nil).Body.String()
	if !strings.Contains(dash, "Your free trial has ended.") || !strings.Contains(dash, "Your change was not saved.") {
		t.Error("dashboard should explain the trial ended")
	}

	// Paying: saves work again.
	setSub("status = 'active', plan = 'standard'")
	if loc := addStaff("c@example.com"); strings.Contains(loc, "plan=ended") || staffCount() != 2 {
		t.Fatalf("active plan save blocked: %q", loc)
	}
	if strings.Contains(do(cookie, http.MethodGet, "/dashboard", nil).Body.String(), "Free trial") {
		t.Error("paid workspace should not show a trial banner")
	}

	// Payment failed: still works, with a warning.
	setSub("status = 'past_due'")
	if loc := addStaff("d@example.com"); strings.Contains(loc, "plan=ended") || staffCount() != 3 {
		t.Fatalf("past due save blocked: %q", loc)
	}
	if !strings.Contains(do(cookie, http.MethodGet, "/dashboard", nil).Body.String(), "payment didn") {
		t.Error("dashboard should warn about the failed payment")
	}

	// Canceled: read-only.
	setSub("status = 'canceled'")
	if loc := addStaff("e@example.com"); loc != "/dashboard?plan=ended" || staffCount() != 3 {
		t.Fatalf("canceled: redirect %q", loc)
	}

	// A workspace with no subscription row falls back to a trial counted
	// from when it was created, instead of locking the user out.
	pool.Exec(ctx, "DELETE FROM subscriptions")
	if loc := addStaff("f@example.com"); strings.Contains(loc, "plan=ended") || staffCount() != 4 {
		t.Fatalf("missing subscription row: %q", loc)
	}
}
