package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Someone marked inactive who taps Clock in is told so and whom to ask,
// starts no shift, and can clock in again once they are active (#1696).
func TestInactiveClockInSaysSo(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_myday_inactive")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner := newAccount(t, ctx, pool, "inactive-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "inactive-neighbor@example.test")
	member, err := accounts.UpsertUser(ctx, "ana@inactive.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, owner.Workspace.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	// The same login is still active in another business.
	if _, err := pool.Exec(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, user_id)
		VALUES ($1, 'Ana', 'Lee', 'Clerk', 'ana@inactive.test', 'inactive', $3), ($2, 'Ana', 'Lee', 'Clerk', 'ana@inactive.test', 'active', $3)`,
		owner.Workspace.ID, neighbor.Workspace.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("i", 43)
	if err := accounts.CreateSession(ctx, member.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	ana := &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
	shifts := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM time_entries`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	ana.expect(http.MethodPost, "/myday/clock", url.Values{"action": {"in"}}, "/myday", "err", "inactive")
	if n := shifts(); n != 0 {
		t.Fatalf("an inactive person started %d shifts", n)
	}
	if body := ana.page("/myday?err=inactive"); !strings.Contains(body, "marked inactive") || !strings.Contains(body, "Ask an owner") {
		t.Fatal("My Day should say they are inactive and whom to ask")
	}

	if _, err := pool.Exec(ctx, `UPDATE staff SET status = 'active' WHERE workspace_id = $1`, owner.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	ana.expect(http.MethodPost, "/myday/clock", url.Values{"action": {"in"}}, "/myday", "msg", "in")
	if n := shifts(); n != 1 {
		t.Fatalf("an active person has %d shifts, want 1", n)
	}
}
