package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// AumKeeper staff can search and page through everyone.
// Runs only against a disposable database (TEST_DATABASE_URL).
func TestAdminUsersPage(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_admin_users")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (email, created_at)
		SELECT 'filler' || n || '@example.com', NOW() - INTERVAL '1 day' FROM generate_series(1, 55) n;
		INSERT INTO users (email, full_name, email_verified_at) VALUES ('ann@example.com', 'Ann Lee', NOW());
		INSERT INTO users (email) VALUES ('new_person@example.com');
		INSERT INTO workspaces (name, created_by) SELECT 'Corner Bakery', id FROM users WHERE email = 'ann@example.com';
		INSERT INTO workspace_members (workspace_id, user_id, role) SELECT id, created_by, 'owner' FROM workspaces;
		INSERT INTO subscriptions (workspace_id, status, plan, trial_ends_at)
		SELECT id, 'trialing', 'trial', NOW() + INTERVAL '3 days' FROM workspaces`); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	h := handlers.NewAdminHandler(render.NewRenderer(loadTemplates(t), false),
		services.NewAdminService(repository.NewAdminRepository(repos), nil),
		services.NewBillingService(nil, nil, services.BillingConfig{AdminEmails: []string{"staff@example.com"}}), nil)
	get := func(target string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req = req.WithContext(handlers.WithAccount(req.Context(),
			domain.Account{User: domain.User{ID: 1, Email: "staff@example.com"}}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", target, rec.Code)
		}
		return rec.Body.String()
	}
	rows := func(body string) int { return strings.Count(body, "data-user=") }

	first := get("/admin/users")
	if rows(first) != domain.AdminUsersPerPage || !strings.Contains(first, "page=2") {
		t.Errorf("first page: %d rows", rows(first))
	}
	if second := get("/admin/users?page=2"); rows(second) != 7 || strings.Contains(second, "page=3") {
		t.Errorf("second page: %d rows", rows(second))
	}
	byBusiness := get("/admin/users?q=corner+BAKERY")
	for _, want := range []string{`data-user="ann@example.com"`, "Ann Lee", "<td>owner</td>", "<td>On trial</td>"} {
		if !strings.Contains(byBusiness, want) {
			t.Errorf("business search missing %q", want)
		}
	}
	if rows(byBusiness) != 1 {
		t.Errorf("business search: %d rows", rows(byBusiness))
	}
	// _ and % are ordinary characters, not wildcards.
	if body := get("/admin/users?q=_"); rows(body) != 1 || !strings.Contains(body, "Never signed in") {
		t.Errorf("underscore search: %d rows", rows(body))
	}
	for _, q := range []string{"%25", "%00zzz", "%ffzzz"} {
		if body := get("/admin/users?q=" + q); rows(body) != 0 || !strings.Contains(body, "No users found.") {
			t.Errorf("search %q: %d rows", q, rows(body))
		}
	}
}
