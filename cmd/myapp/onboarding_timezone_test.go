package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// Setup asks for the business time zone (#537). The page works with no
// JavaScript: plain form posts below, as a browser without scripts sends
// them. The server never picks a zone from the state, refuses a zone the
// Data page would refuse, and a Phoenix owner's late-evening sale counts on
// that evening's business day instead of Central time's next day.
func TestOnboardingSavesTheBusinessTimeZone(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	const origin = "https://app.test"
	t.Setenv("BASE_URL", origin)
	t.Setenv("APP_ENV", "production")
	t.Setenv("APP_TIMEZONE", "")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("ADMIN_EMAILS", "")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_onboarding_timezone")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mailer := &captureMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	send := func(method, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		req.RemoteAddr = "192.0.2.7:1234"
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", origin)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	signIn := func(email string) *http.Cookie {
		t.Helper()
		if rec := send(http.MethodPost, "/auth/start", url.Values{"email": {email}}, nil); rec.Code != http.StatusSeeOther {
			t.Fatalf("start %s: %d", email, rec.Code)
		}
		m := mailer.sent[len(mailer.sent)-1]
		for _, word := range strings.Fields(m.Body) {
			if u, err := url.Parse(word); err == nil && m.To == email && strings.HasPrefix(word, origin+"/auth/verify?token=") {
				rec := send(http.MethodPost, "/auth/verify", url.Values{"token": {u.Query().Get("token")}}, nil)
				for _, c := range rec.Result().Cookies() {
					if c.Name == handlers.SessionCookie {
						return c
					}
				}
			}
		}
		t.Fatalf("no session for %s", email)
		return nil
	}
	savedZone := func(email string) string {
		t.Helper()
		var zone string
		if err := pool.QueryRow(ctx, `SELECT w.time_zone FROM workspaces w JOIN users u ON u.id = w.created_by WHERE u.email = $1`, email).Scan(&zone); err != nil {
			t.Fatalf("workspace for %s: %v", email, err)
		}
		return zone
	}

	owner := signIn("phoenix-owner@example.test")
	// The full form lists zones (#1204: the quick page sends the device zone).
	form := send(http.MethodGet, "/onboarding?details=1", nil, owner).Body.String()
	if !strings.Contains(form, `name="timeZone"`) || !strings.Contains(form, `<option value="America/Phoenix">`) {
		t.Fatal("setup form has no time zone choice")
	}
	if strings.Contains(form, "data-time-zone data-posted") {
		t.Fatal("a fresh form must not carry the posted marker, or the page would not suggest the device zone")
	}
	if strings.Contains(form, `" selected>`) {
		t.Fatal("the server must not preselect a zone; only the page suggests the device's zone")
	}

	setup := func(zone string) url.Values {
		return url.Values{"fullName": {"Pat Owner"}, "businessName": {"Desert Goods"}, "state": {"Arizona"}, "timeZone": {zone}}
	}
	for _, bad := range []string{"Mars/Olympus", "Local", "posix/America/Phoenix"} {
		rec := send(http.MethodPost, "/onboarding", setup(bad), owner)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Choose your time zone from the list") {
			t.Fatalf("zone %q: status %d, want 422 with the field error", bad, rec.Code)
		}
	}
	if got := send(http.MethodGet, "/onboarding", nil, owner); got.Code != http.StatusOK {
		t.Fatalf("an invalid zone must not create the business: %d %s", got.Code, got.Header().Get("Location"))
	}

	// A zone the page added from the device stays chosen when another field
	// sends the form back.
	resend := setup("America/Indiana/Indianapolis")
	resend.Set("businessName", "")
	body := send(http.MethodPost, "/onboarding", resend, owner).Body.String()
	if !strings.Contains(body, `<option value="America/Indiana/Indianapolis" selected>`) {
		t.Fatal("posted device zone was not kept on the returned form")
	}

	// "Not sure yet" with another field wrong comes back marked as posted, with
	// the empty option still chosen, so the page does not swap in the device zone.
	notSure := setup("")
	notSure.Set("businessName", "")
	notSure.Set("state", "")
	body = send(http.MethodPost, "/onboarding", notSure, owner).Body.String()
	if !strings.Contains(body, "data-time-zone data-posted") {
		t.Fatal("returned form is missing the posted marker on the time zone select")
	}
	if strings.Contains(body, `" selected>`) {
		t.Fatal("a zone was selected although the person chose Not sure yet")
	}

	if rec := send(http.MethodPost, "/onboarding", setup("America/Phoenix"), owner); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != handlers.BusinessSetupPath {
		t.Fatalf("create: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if got := savedZone("phoenix-owner@example.test"); got != "America/Phoenix" {
		t.Fatalf("saved zone %q", got)
	}
	if rec := send(http.MethodGet, "/data", nil, owner); !strings.Contains(rec.Body.String(), "Sales and shift reports use America/Phoenix") {
		t.Fatalf("data page does not use the saved zone (status %d)", rec.Code)
	}

	// 22:30 in Phoenix on March 14 is 00:30 on March 15 in Chicago. The
	// signed-in context carries the saved zone, so the sale is on the 14th.
	acct := domain.Account{Workspace: &domain.Workspace{TimeZone: savedZone("phoenix-owner@example.test")}}
	loc := config.BusinessLocation(handlers.WithAccount(ctx, acct), config.Location())
	lateSale := time.Date(2026, 3, 15, 5, 30, 0, 0, time.UTC)
	if got := config.BusinessDate(lateSale, loc).Format(time.DateOnly); got != "2026-03-14" {
		t.Fatalf("Phoenix 22:30 sale lands on %s, want 2026-03-14", got)
	}
	if got := config.BusinessDate(lateSale, config.Location()).Format(time.DateOnly); got != "2026-03-15" {
		t.Fatalf("control: the Central default puts it on %s", got)
	}

	// Choosing "Not sure yet" keeps today's behaviour: no zone stored.
	unsure := signIn("unsure-owner@example.test")
	if rec := send(http.MethodPost, "/onboarding", setup(""), unsure); rec.Code != http.StatusSeeOther {
		t.Fatalf("create without zone: %d", rec.Code)
	}
	if got := savedZone("unsure-owner@example.test"); got != "" {
		t.Fatalf("zone stored without a choice: %q", got)
	}
}
