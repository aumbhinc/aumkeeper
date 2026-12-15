package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A session stays with the business it opened (#547). Someone in two
// businesses who loses access to the first must be signed out, not moved
// into the second, where a tab still open on the first could save.
func TestSessionStaysWithItsBusiness(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	suffix := time.Now().Format("150405.000000")
	email := func(who string) string { return "pin-" + who + "-" + suffix + "@example.test" }
	repo := NewAccountRepository(New(pool))
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	session := func(userID int, name string, expires time.Time) []byte {
		t.Helper()
		h := []byte("pin-session-" + name + "-" + suffix)
		if err := repo.CreateSession(ctx, userID, h, expires); err != nil {
			t.Fatal(err)
		}
		return h
	}
	load := func(h []byte) (domain.Account, error) { return repo.AccountBySession(ctx, h, time.Now()) }
	pinnedTo := func(h []byte) int {
		t.Helper()
		var ws *int
		if err := pool.QueryRow(ctx, `SELECT workspace_id FROM sessions WHERE token_hash = $1`, h).Scan(&ws); err != nil {
			t.Fatal(err)
		}
		if ws == nil {
			return 0
		}
		return *ws
	}
	exists := func(h []byte) bool {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM sessions WHERE token_hash = $1`, h).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}

	a := newWorkspace(t, ctx, pool, email("owner-a"))
	b := newWorkspace(t, ctx, pool, email("owner-b"))
	staff, err := repo.UpsertUser(ctx, email("staff"))
	if err != nil {
		t.Fatal(err)
	}
	// Staff joined A first, then B.
	exec(`INSERT INTO workspace_members (workspace_id, user_id, role, created_at) VALUES ($1, $2, 'member', NOW() - INTERVAL '1 day')`, a.ID, staff.ID)
	exec(`INSERT INTO workspace_members (workspace_id, user_id, role, created_at) VALUES ($1, $2, 'admin', NOW())`, b.ID, staff.ID)

	first := session(staff.ID, "first", now.Add(time.Hour))
	acct, err := load(first)
	if err != nil || acct.Workspace == nil || acct.Workspace.ID != a.ID || acct.Role != domain.RoleMember {
		t.Fatalf("first session: %+v %v", acct, err)
	}
	if got := pinnedTo(first); got != a.ID {
		t.Fatalf("pinned to %d, want %d", got, a.ID)
	}

	// A role change counts on the very next request.
	exec(`UPDATE workspace_members SET role = 'admin' WHERE workspace_id = $1 AND user_id = $2`, a.ID, staff.ID)
	if acct, err := load(first); err != nil || acct.Role != domain.RoleAdmin {
		t.Fatalf("after role change: %+v %v", acct, err)
	}

	// Losing access to A ends the session; it does not move into B.
	exec(`DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, a.ID, staff.ID)
	if acct, err := load(first); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after losing access to A the session still works: workspace %+v, err %v", acct.Workspace, err)
	}
	// Signing in again opens B.
	second := session(staff.ID, "second", now.Add(time.Hour))
	if acct, err := load(second); err != nil || acct.Workspace == nil || acct.Workspace.ID != b.ID {
		t.Fatalf("second session: %+v %v", acct, err)
	}

	// Deleting a business ends the sessions pinned to it, and its members'
	// unpinned sessions, so none of them moves into another business.
	c := newWorkspace(t, ctx, pool, email("owner-c"))
	other, err := repo.UpsertUser(ctx, email("other"))
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO workspace_members (workspace_id, user_id, role, created_at) VALUES ($1, $2, 'member', NOW() - INTERVAL '1 day')`, c.ID, other.ID)
	exec(`INSERT INTO workspace_members (workspace_id, user_id, role, created_at) VALUES ($1, $2, 'member', NOW())`, b.ID, other.ID)
	used := session(other.ID, "used", now.Add(time.Hour))
	if acct, err := load(used); err != nil || acct.Workspace.ID != c.ID {
		t.Fatalf("used session: %+v %v", acct, err)
	}
	unused := session(other.ID, "unused", now.Add(time.Hour)) // never opened, so not pinned
	if pinnedTo(unused) != 0 {
		t.Fatal("unused session already pinned")
	}
	if err := DeleteWorkspace(ctx, New(pool), c.ID, "session pin test"); err != nil {
		t.Fatal(err)
	}
	if exists(used) || exists(unused) {
		t.Fatalf("sessions survived deleting their business: used=%v unused=%v", exists(used), exists(unused))
	}
	if !exists(second) {
		t.Fatal("deleting C signed out someone who was never in C")
	}

	// Expired sessions don't load.
	if _, err := load(session(staff.ID, "expired", now.Add(-time.Minute))); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired session: %v", err)
	}

	// Someone signed in before they had a business is pinned once they have one.
	early, err := repo.UpsertUser(ctx, email("early"))
	if err != nil {
		t.Fatal(err)
	}
	before := session(early.ID, "before", now.Add(time.Hour))
	if acct, err := load(before); err != nil || acct.Workspace != nil {
		t.Fatalf("no business yet: %+v %v", acct, err)
	}
	ws, err := repo.CreateWorkspace(ctx, early.ID, "Early", domain.Workspace{Name: email("early-biz")})
	if err != nil {
		t.Fatal(err)
	}
	if acct, err := load(before); err != nil || acct.Workspace == nil || acct.Workspace.ID != ws.ID || pinnedTo(before) != ws.ID {
		t.Fatalf("after creating a business: %+v %v (pinned %d)", acct, err, pinnedTo(before))
	}
}
