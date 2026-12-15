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
	"aumkeeper/internal/growth"
	"aumkeeper/internal/render"
)

// Public pages carry the (inline) journey script and the entry field; tool results
// and the demo mark completion without carrying anything typed.
func TestJourneyMarkup(t *testing.T) {
	app := buildRoutes(render.NewRenderer(loadTemplates(t), false), nil)
	get := func(method, path string, form url.Values) string {
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: %d", method, path, rec.Code)
		}
		return rec.Body.String()
	}
	for path, key := range map[string]string{
		"/": "home", "/help": "help", "/demo": "sale-demo", "/about": "about", "/features/orders": "feature-orders",
		"/for/grocery-stores": "industry-grocery-stores", "/tools/profit-margin-calculator": "tool-profit-margin",
	} {
		body := get(http.MethodGet, path, nil)
		if !strings.Contains(body, `<script data-journey data-page="`+key+`">`) {
			t.Errorf("%s: journey script for %q missing", path, key)
		}
		if !growth.ValidPath(key) {
			t.Errorf("%q is not an allowed entry path", key)
		}
		if strings.Contains(body, `id="start"`) && !strings.Contains(body, `name="entry" value="`+key+`"`) {
			t.Errorf("%s: sign-up form lacks entry %q", path, key)
		}
		if strings.Contains(body, `data-journey-event="`) {
			t.Errorf("%s: completion marked before anything was done", path)
		}
	}
	result := get(http.MethodPost, "/tools/profit-margin-calculator", url.Values{"cost": {"4"}, "price": {"10"}, "units": {"100"}})
	if !strings.Contains(result, `data-journey-event="tool_completed"`) {
		t.Error("calculator result is not marked complete")
	}
}

// Anonymous events, sign-up entry, activation and paid steps stay apart,
// duplicates are not double counted per business, and nothing typed is kept.
func TestJourneyThroughFirstSale(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	const origin = "https://app.test"
	t.Setenv("BASE_URL", origin)
	t.Setenv("APP_ENV", "production")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("ADMIN_EMAILS", "")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_journey")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mailer := &captureMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	send := func(method, path string, form url.Values, headers map[string]string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		req.RemoteAddr = "192.0.2.1:1234"
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", origin)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	event := func(name, path string, headers map[string]string, want int) {
		t.Helper()
		rec := send(http.MethodPost, "/growth/event", url.Values{"event": {name}, "path": {path}}, headers, nil)
		if rec.Code != want {
			t.Fatalf("event %s on %s: got %d, want %d", name, path, rec.Code, want)
		}
	}

	// Anonymous events: two tabs entered on the calculator, one finished it,
	// one visitor sent Global Privacy Control, one sent junk.
	event("landing_entry", "tool-profit-margin", nil, http.StatusNoContent)
	event("landing_entry", "tool-profit-margin", nil, http.StatusNoContent)
	event("tool_completed", "tool-profit-margin", nil, http.StatusNoContent)
	event("landing_entry", "tool-profit-margin", map[string]string{"Sec-GPC": "1"}, http.StatusNoContent)
	event("landing_entry", "sale-demo", map[string]string{"DNT": "1"}, http.StatusNoContent)
	event("demo_completed", "sale-demo", nil, http.StatusNoContent)
	event("landing_entry", "https://elsewhere.test/?email=a@b.c", nil, http.StatusBadRequest)
	event("purchase", "home", nil, http.StatusBadRequest)
	if rec := send(http.MethodPost, "/growth/event", url.Values{"event": {"landing_entry"}, "path": {"home"}}, map[string]string{"Origin": "https://elsewhere.test", "Sec-Fetch-Site": "cross-site"}, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site event: got %d", rec.Code)
	}

	// Sign up from the calculator page and set up a business.
	const email = "journey-owner@example.test"
	if rec := send(http.MethodPost, "/auth/start", url.Values{"email": {email}, "entry": {"tool-profit-margin"}}, nil, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("sign-up start: %d", rec.Code)
	}
	var token string
	for _, w := range strings.Fields(mailer.sent[len(mailer.sent)-1].Body) {
		if strings.HasPrefix(w, origin+"/auth/verify?token=") {
			u, err := url.Parse(w)
			if err != nil {
				t.Fatal(err)
			}
			token = u.Query().Get("token")
		}
	}
	if token == "" {
		t.Fatal("no sign-in link emailed")
	}
	rec := send(http.MethodPost, "/auth/verify", url.Values{"token": {token}}, nil, nil)
	var owner *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == handlers.SessionCookie {
			owner = c
		}
	}
	if owner == nil {
		t.Fatalf("verify: %d, no session", rec.Code)
	}
	setup := url.Values{"fullName": {"Jane Owner"}, "businessName": {"Journey Shop"}, "state": {"Texas"}}
	if rec := send(http.MethodPost, "/onboarding", setup, nil, owner); rec.Code != http.StatusSeeOther {
		t.Fatalf("create workspace: %d", rec.Code)
	}
	// The first page wins: a later entry does not change it.
	if err := growth.RecordSignupEntry(ctx, pool, email, "home"); err != nil {
		t.Fatal(err)
	}

	var wsID int64
	var entry *string
	if err := pool.QueryRow(ctx, `SELECT workspace_id, entry_path FROM growth_conversion_events WHERE event_type = 'workspace_created'`).Scan(&wsID, &entry); err != nil || entry == nil || *entry != "tool-profit-margin" {
		t.Fatalf("workspace_created entry %v, err %v", entry, err)
	}
	// First sale and plan activation, twice each: one row per business.
	for range 2 {
		for _, ev := range []string{"first_paid_sale", "in_person_plan_activated"} {
			if _, err := pool.Exec(ctx, `INSERT INTO growth_conversion_events (workspace_id, event_type) VALUES ($1, $2) ON CONFLICT DO NOTHING`, wsID, ev); err != nil {
				t.Fatal(err)
			}
		}
	}
	// A business set up before entry paths were recorded.
	var oldID int64
	if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name) VALUES ('Synthetic older shop') RETURNING id`).Scan(&oldID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO growth_conversion_events (workspace_id, event_type) VALUES ($1, 'workspace_created')`, oldID); err != nil {
		t.Fatal(err)
	}

	rows, err := growth.Report(ctx, pool, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]growth.PathRow{}
	for _, r := range rows {
		got[r.Path] = r
	}
	want := map[string]growth.PathRow{
		"tool-profit-margin": {Path: "tool-profit-margin", Visits: 2, ToolsCompleted: 1, Workspaces: 1, FirstSales: 1, PlansActivated: 1},
		"sale-demo":          {Path: "sale-demo", DemosCompleted: 1},
		growth.Unknown:       {Path: growth.Unknown, Workspaces: 1},
	}
	if len(got) != len(want) {
		t.Fatalf("report rows %+v, want %+v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: got %+v, want %+v", k, got[k], w)
		}
	}

	// Events and sign-up must not leave client addresses behind.
	var hits int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM rate_limit_hits WHERE key LIKE 'growth-event%'`).Scan(&hits); err != nil || hits != 0 {
		t.Fatalf("event limiter stored %d rows in rate_limit_hits, err %v", hits, err)
	}
	// A first sign-up with no valid entry does not lock in "unknown".
	if err := growth.RecordSignupEntry(ctx, pool, "other@example.test", "junk"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO users (email, signup_entry) VALUES ('later@example.test', 'unknown')`); err != nil {
		t.Fatal(err)
	}
	if err := growth.RecordSignupEntry(ctx, pool, "later@example.test", "sale-demo"); err != nil {
		t.Fatal(err)
	}
	var later string
	if err := pool.QueryRow(ctx, `SELECT signup_entry FROM users WHERE email = 'later@example.test'`).Scan(&later); err != nil || later != "sale-demo" {
		t.Fatalf("unknown entry not replaced: %q, %v", later, err)
	}

	// Anonymous counts hold no identifier, address or input.
	var cols string
	if err := pool.QueryRow(ctx, `SELECT string_agg(column_name, ',' ORDER BY column_name) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'growth_journey_counts'`).Scan(&cols); err != nil || cols != "day,entry_path,event_type,events" {
		t.Fatalf("growth_journey_counts columns %q, err %v", cols, err)
	}
}
