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
	"aumkeeper/internal/digest"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Owners and admins get one digest a day listing what needs attention;
// members don't; each person can turn parts off; quiet businesses get none.
func TestDailyDigest(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_digest")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	join := func(ws int, email, role string) domain.User {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, ws, u.ID, role)
		return u
	}

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	admin := join(ws, "admin@example.com", "admin")
	join(ws, "member@example.com", "member")
	newAccount(t, ctx, pool, "quiet@example.com") // nothing to act on

	exec(`INSERT INTO tasks (workspace_id, title, due_date) VALUES ($1, 'Count the till', CURRENT_DATE - 3)`, ws)
	exec(`INSERT INTO products (workspace_id, sku, name, price, stock_quantity, reorder_level) VALUES ($1, 'M', 'Oat milk', 3, 0, 6)`, ws)
	exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason) SELECT workspace_id, id, -4, 0, 'sale' FROM products`)
	// Never counted, so it is not said to be out of stock (#1650).
	exec(`INSERT INTO products (workspace_id, sku, name, price, stock_quantity, reorder_level) VALUES ($1, 'N', 'Imported mug', 3, 0, 6)`, ws)

	store := repository.NewDigestStore(repository.New(pool))
	box := &captureMailer{}
	now := time.Now()
	morning := time.Date(now.Year(), now.Month(), now.Day(), 9, 0, 0, 0, time.Local)
	sender := &digest.Sender{Store: store, Mail: box, BaseURL: "https://app.test", Loc: time.Local, Now: func() time.Time { return morning }}

	n, err := sender.RunOnce(ctx)
	if err != nil || n != 2 {
		t.Fatalf("first run: %d %v; want owner and admin", n, err)
	}
	got := map[string]string{}
	for _, m := range box.sent {
		got[m.To] = m.Subject + "\n" + m.Body
	}
	if _, ok := got["member@example.com"]; ok {
		t.Error("members don't get the digest")
	}
	if s := got["owner@example.com"]; !strings.Contains(s, "1 overdue task and 1 product to restock") || !strings.Contains(s, "Count the till (Unassigned · due") ||
		!strings.Contains(s, "Oat milk (out of stock · reorder at 6)") {
		t.Errorf("owner digest:\n%s", s)
	} else if strings.Contains(s, "Imported mug") {
		t.Errorf("the digest lists a product nobody has counted:\n%s", s)
	}
	if n, _ := sender.RunOnce(ctx); n != 0 {
		t.Fatalf("second run the same day sent %d", n)
	}

	// The admin keeps only invoices (nothing overdue there): no email
	// tomorrow. A member can't change settings.
	renderer := render.NewRenderer(loadTemplates(t), false)
	h := func(acct domain.Account) http.Handler {
		return asAccount(acct, handlers.NewNotificationsHandler(renderer, store, true))
	}
	adminAcct := domain.Account{User: admin, Workspace: owner.Workspace, Role: domain.RoleAdmin}
	form := url.Values{"invoices": {"1"}}
	req := httptest.NewRequest(http.MethodPost, "/notifications", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h(adminAcct).ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save prefs: %d", rec.Code)
	}
	page := httptest.NewRecorder()
	h(adminAcct).ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/notifications?saved=1", nil))
	if body := page.Body.String(); !strings.Contains(body, `name="invoices" value="1" checked`) || strings.Contains(body, `name="tasks" value="1" checked`) {
		t.Error("page should show the saved choices")
	}
	memberAcct := domain.Account{User: domain.User{ID: 999}, Workspace: owner.Workspace, Role: domain.RoleMember}
	rec = httptest.NewRecorder()
	h(memberAcct).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/notifications", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member save: %d", rec.Code)
	}

	box.sent = nil
	tomorrow := morning.AddDate(0, 0, 1)
	sender.Now = func() time.Time { return tomorrow }
	if n, _ := sender.RunOnce(ctx); n != 1 || box.sent[0].To != "owner@example.com" {
		t.Fatalf("next day: %d sent to %+v; want only the owner", n, box.sent)
	}
}
