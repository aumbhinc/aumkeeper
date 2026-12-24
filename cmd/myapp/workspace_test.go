package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// App pages require sign-in, and each workspace sees only its own staff.
// Runs only against a disposable database (TEST_DATABASE_URL).
func TestWorkspaceAccess(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_workspace")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repos := repository.New(pool)
	mailer := &captureMailer{}
	onboarding := services.NewOnboardingService(repository.NewAccountRepository(repos), mailer)
	staffRepo := repository.NewStaffRepository(repos)
	staffSvc := services.NewStaffService(staffRepo)
	clockSvc := services.NewTimeClockService(staffRepo, repository.NewTimeEntryRepository(repos))
	r := render.NewRenderer(loadTemplates(t), false)

	mux := http.NewServeMux()
	auth := handlers.NewOnboardingHandler(r, onboarding, "https://app.test", false)
	mux.Handle("/auth/", auth)
	mux.Handle("/onboarding", auth)
	protect := func(h http.Handler) http.Handler { return handlers.RequireWorkspace(onboarding, h) }
	mux.Handle("/dashboard", protect(handlers.NewDashboardHandler(r)))
	mux.Handle("/staffs", protect(handlers.NewStaffsHandler(r, staffSvc)))
	mux.Handle("/addstaff", protect(handlers.NewAddStaffHandler(r, staffSvc)))
	mux.Handle("/timeclock", protect(handlers.NewTimeClockHandler(r, clockSvc)))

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

	// signIn runs the email-link flow and returns the session cookie.
	signIn := func(email string) *http.Cookie {
		t.Helper()
		do(nil, http.MethodPost, "/auth/start", url.Values{"email": {email}})
		body := mailer.sent[len(mailer.sent)-1].Body
		i := strings.Index(body, "?token=")
		token := strings.Fields(body[i+len("?token="):])[0]
		rec := do(nil, http.MethodPost, "/auth/verify", url.Values{"token": {token}})
		for _, c := range rec.Result().Cookies() {
			if c.Name == handlers.SessionCookie {
				return c
			}
		}
		t.Fatalf("no session cookie for %s", email)
		return nil
	}
	onboard := func(c *http.Cookie, business string) {
		t.Helper()
		rec := do(c, http.MethodPost, "/onboarding", url.Values{
			"fullName": {"Pat Owner"}, "businessName": {business},
			"industry": {"Retail"}, "teamSize": {"Just me"}, "state": {"Ohio"},
		})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("onboard %s: %d %s", business, rec.Code, rec.Body.String())
		}
	}

	// Signed out: every app page sends you to sign in.
	for _, p := range []string{"/dashboard", "/staffs", "/addstaff", "/timeclock"} {
		if loc := do(nil, http.MethodGet, p, nil).Header().Get("Location"); loc != "/?err=signin" {
			t.Errorf("GET %s signed out: redirect %q", p, loc)
		}
	}
	if loc := do(nil, http.MethodPost, "/addstaff", url.Values{"firstName": {"X"}}).Header().Get("Location"); loc != "/?err=signin" {
		t.Errorf("POST /addstaff signed out: redirect %q", loc)
	}
	bogus := &http.Cookie{Name: handlers.SessionCookie, Value: strings.Repeat("a", 43)}
	if loc := do(bogus, http.MethodGet, "/staffs", nil).Header().Get("Location"); loc != "/?err=signin" {
		t.Errorf("bogus session: redirect %q", loc)
	}

	// Signed in without a workspace: sent to setup.
	alice := signIn("alice@example.com")
	if loc := do(alice, http.MethodGet, "/staffs", nil).Header().Get("Location"); loc != "/onboarding" {
		t.Errorf("no workspace: redirect %q", loc)
	}
	onboard(alice, "Alice's Bakery")

	rec := do(alice, http.MethodGet, "/dashboard?welcome=1", nil)
	body := rec.Body.String()
	for _, want := range []string{", Pat</h1>", "Alice&#39;s Bakery is ready.", "alice@example.com", `action="/auth/logout"`} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("app pages must not be cached: %q", cc)
	}

	addStaff := func(c *http.Cookie, first, email string) {
		t.Helper()
		rec := do(c, http.MethodPost, "/addstaff", url.Values{
			"firstName": {first}, "lastName": {"Smith"}, "role": {"Baker"},
			"email": {email}, "phoneNumber": {"555-123-4567"},
		})
		if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/staffs?msg=added&staff=") {
			t.Fatalf("add %s: %d %q", first, rec.Code, loc)
		}
	}
	addStaff(alice, "Annie", "annie@example.com")

	bob := signIn("bob@example.com")
	onboard(bob, "Bob's Garage")
	// Same staff email in a different business is fine.
	addStaff(bob, "Bobby", "annie@example.com")

	aliceStaff := do(alice, http.MethodGet, "/staffs", nil).Body.String()
	bobStaff := do(bob, http.MethodGet, "/staffs", nil).Body.String()
	if !strings.Contains(aliceStaff, "Annie Smith") || strings.Contains(aliceStaff, "Bobby Smith") {
		t.Error("Alice should see only her staff")
	}
	if !strings.Contains(bobStaff, "Bobby Smith") || strings.Contains(bobStaff, "Annie Smith") {
		t.Error("Bob should see only his staff")
	}

	// Bob cannot clock in Alice's staff member by guessing the ID.
	var annieID int
	if err := pool.QueryRow(ctx, "SELECT id FROM staff WHERE first_name = 'Annie'").Scan(&annieID); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"staff_id": {itoa(annieID)}, "action": {"in"}}
	if loc := do(bob, http.MethodPost, "/timeclock", form).Header().Get("Location"); !strings.Contains(loc, "err=unknown") {
		t.Fatalf("cross-workspace clock in: %q", loc)
	}
	var open int
	pool.QueryRow(ctx, "SELECT count(*) FROM time_entries").Scan(&open)
	if open != 0 {
		t.Fatal("cross-workspace clock in created a shift")
	}
	if loc := do(alice, http.MethodPost, "/timeclock", form).Header().Get("Location"); !strings.Contains(loc, "msg=in") {
		t.Fatalf("own clock in: %q", loc)
	}
	if strings.Contains(do(bob, http.MethodGet, "/timeclock", nil).Body.String(), "Annie") {
		t.Error("Bob's timeclock shows Alice's staff")
	}

	// After sign-out the old cookie no longer works.
	do(alice, http.MethodPost, "/auth/logout", nil)
	if loc := do(alice, http.MethodGet, "/dashboard", nil).Header().Get("Location"); loc != "/?err=signin" {
		t.Errorf("after logout: %q", loc)
	}

}

func itoa(n int) string { return strconv.Itoa(n) }
