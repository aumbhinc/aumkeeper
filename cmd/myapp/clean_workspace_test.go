package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
)

// A new business starts with nothing in it (#537, #142). The public /demo
// page is client-side and writes nothing, so no sample product, customer,
// sale or invoice may exist in a real workspace, and so none can reach live
// totals. The check scans every table that has a workspace_id column rather
// than a fixed list, so a table added later that seeds sample rows at setup
// fails here. Setup submitted twice (a double tap, or a second tab after an
// interruption) leaves one business.
func TestNewWorkspaceHasNoSeededData(t *testing.T) {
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
	pool := isolatedPool(t, ctx, dbURL, "e2e_clean_workspace")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mailer := &captureMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	send := func(method, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		req.RemoteAddr = "192.0.2.9:1234"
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

	const email = "clean-owner@example.test"
	owner := signIn(email)
	setup := url.Values{"fullName": {"Clean Owner"}, "businessName": {"Clean Shop"}, "state": {"Texas"}}
	if rec := send(http.MethodPost, "/onboarding", setup, owner); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != handlers.BusinessSetupPath {
		t.Fatalf("create workspace: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// The same form sent again does not make a second business.
	if rec := send(http.MethodPost, "/onboarding", setup, owner); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/dashboard" {
		t.Fatalf("repeat setup: %d %q, want 303 to /dashboard", rec.Code, rec.Header().Get("Location"))
	}
	var workspaces int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workspaces w JOIN users u ON u.id = w.created_by WHERE u.email = $1`, email).Scan(&workspaces); err != nil || workspaces != 1 {
		t.Fatalf("workspaces for the owner: %d (error %v), want 1", workspaces, err)
	}
	var workspaceID int64
	if err := pool.QueryRow(ctx, `SELECT w.id FROM workspaces w JOIN users u ON u.id = w.created_by WHERE u.email = $1`, email).Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}

	// Records setup is meant to create: the owner's membership, the trial and
	// its entitlement, the signed-in session, and the audit and conversion
	// events that record the creation. None is a product, customer, sale or
	// other business record.
	allowed := map[string]bool{
		"workspace_members": true, "subscriptions": true, "entitlement_grants": true,
		"sessions": true, "audit_events": true, "growth_conversion_events": true,
	}
	rows, err := pool.Query(ctx, `
		SELECT c.table_name
		FROM information_schema.columns c
		JOIN information_schema.tables t
		  ON t.table_schema = c.table_schema AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE'
		WHERE c.table_schema = current_schema() AND c.column_name = 'workspace_id'
		ORDER BY c.table_name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(tables) < 10 {
		t.Fatalf("found only %d tables with a workspace_id column; the scan is not looking at the schema", len(tables))
	}
	for _, name := range tables {
		if allowed[name] {
			continue
		}
		var n int
		// The name comes from information_schema, not from a request.
		if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %q WHERE workspace_id = $1`, name), workspaceID).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		if n != 0 {
			t.Errorf("a new workspace has %d rows in %s; setup must not seed sample or demo records", n, name)
		}
	}

	// With nothing recorded, live totals are zero.
	today := time.Now()
	report := url.Values{"from": {today.AddDate(0, 0, -1).Format(time.DateOnly)}, "to": {today.AddDate(0, 0, 1).Format(time.DateOnly)}}
	body := send(http.MethodGet, "/executive?"+report.Encode(), nil, owner).Body.String()
	for _, want := range []string{`Net sales</div><div class="value">$0.00`, `Net collections</div><div class="value">$0.00`} {
		if !strings.Contains(body, want) {
			t.Fatalf("empty workspace report missing %q", want)
		}
	}
	if rec := send(http.MethodGet, "/dashboard", nil, owner); rec.Code != http.StatusOK {
		t.Fatalf("empty dashboard: %d", rec.Code)
	}
	if body := send(http.MethodGet, "/products", nil, owner).Body.String(); strings.Contains(body, `class="tile"`) {
		t.Fatal("empty workspace lists a product")
	}
}
