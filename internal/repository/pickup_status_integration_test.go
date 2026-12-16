package repository

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestPickupStatusLinks covers the guest's private order link (#526): only
// the digest is stored, the link opens only within its own store, reissuing
// retires the old link, revocation and expiry work, and recovery matches the
// checkout email without revealing anything on a mismatch.
func TestPickupStatusLinks(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}

	a := newWorkspace(t, ctx, pool, "status-a@example.test")
	b := newWorkspace(t, ctx, pool, "status-b@example.test")
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	for _, s := range []Storefront{
		{WorkspaceID: a.ID, Slug: "status-a", DisplayName: "Shop A", PickupAddress: "12 Main St", Enabled: true},
		{WorkspaceID: b.ID, Slug: "status-b", DisplayName: "Shop B", PickupAddress: "34 Oak Ave", Enabled: true},
	} {
		if err := SaveStorefront(ctx, pool, s.WorkspaceID, s); err != nil {
			t.Fatal(err)
		}
	}
	var coffee int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'COF', 'Coffee', 10, 5, 'active', true, true, 10) RETURNING id`, a.ID).Scan(&coffee); err != nil {
		t.Fatal(err)
	}
	order, err := CreateGuestPickup(ctx, pool, GuestPickup{
		WorkspaceID: a.ID, Slug: "status-a", Name: "Ana Lee", Email: "Ana@Example.test", Phone: "555-0100",
		Token: strings.Repeat("s", 40), ExpectedCents: 2000, UnitPrices: []int64{1000},
		Items: []domain.OrderItem{{ProductID: coffee, Quantity: 2}},
	})
	if err != nil {
		t.Fatalf("place pickup order: %v", err)
	}

	now := time.Now()
	token, err := IssuePickupStatusLink(ctx, pool, a.ID, order.ID, now)
	if err != nil {
		t.Fatalf("issue link: %v", err)
	}
	if !validStatusToken(token) {
		t.Fatalf("issued token %q has the wrong shape", token)
	}
	var stored int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM pickup_status_links WHERE token_digest = convert_to($1, 'UTF8')`, token).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Error("the raw link secret was stored")
	}

	status, err := PickupStatusByToken(ctx, pool, a.ID, token, now)
	if err != nil {
		t.Fatalf("open link: %v", err)
	}
	if status.OrderID != order.ID || status.Stage != "new" || status.DueCents != 2000 || status.TotalCents != 2000 ||
		len(status.Lines) != 1 || status.Lines[0].Quantity != 2 || status.Lines[0].Name != "Coffee" {
		t.Errorf("status = %+v", status)
	}

	// Stage changes made by the store show on the page.
	if _, err := pool.Exec(ctx, `UPDATE pickup_workflows SET stage = 'ready', ready_at = NOW() WHERE order_id = $1`, order.ID); err != nil {
		t.Fatal(err)
	}
	if status, err := PickupStatusByToken(ctx, pool, a.ID, token, now); err != nil || status.Stage != "ready" || status.Terminal() {
		t.Errorf("after ready: stage %q, err %v", status.Stage, err)
	}

	changed := token[:42] + "A"
	if changed == token {
		changed = token[:42] + "B"
	}
	// Another store, a changed secret and a malformed one all fail alike.
	for name, try := range map[string]func() error{
		"other store": func() error { _, err := PickupStatusByToken(ctx, pool, b.ID, token, now); return err },
		"changed":     func() error { _, err := PickupStatusByToken(ctx, pool, a.ID, changed, now); return err },
		"malformed":   func() error { _, err := PickupStatusByToken(ctx, pool, a.ID, "ORD-0001", now); return err },
		"expired": func() error {
			_, err := PickupStatusByToken(ctx, pool, a.ID, token, now.Add(PickupStatusLinkTTL+time.Minute))
			return err
		},
	} {
		if err := try(); !errors.Is(err, ErrStatusLink) {
			t.Errorf("%s: got %v, want ErrStatusLink", name, err)
		}
	}
	// A link can't be issued for another store's order.
	if _, err := IssuePickupStatusLink(ctx, pool, b.ID, order.ID, now); !errors.Is(err, ErrNotFound) {
		t.Errorf("issue for another store: got %v, want ErrNotFound", err)
	}

	// Reissuing (recovery) retires the old link.
	fresh, err := IssuePickupStatusLink(ctx, pool, a.ID, order.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PickupStatusByToken(ctx, pool, a.ID, token, now); !errors.Is(err, ErrStatusLink) {
		t.Errorf("old link after reissue: got %v, want ErrStatusLink", err)
	}
	if _, err := PickupStatusByToken(ctx, pool, a.ID, fresh, now); err != nil {
		t.Errorf("new link: %v", err)
	}

	// Revocation.
	if err := RevokePickupStatusLink(ctx, pool, a.ID, order.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := PickupStatusByToken(ctx, pool, a.ID, fresh, now); !errors.Is(err, ErrStatusLink) {
		t.Errorf("revoked link: got %v, want ErrStatusLink", err)
	}

	// Staff revoke (#526): scoped to their own business's online pickup
	// orders, idempotent, and the guest can still recover a new link.
	staff := NewPickupWorkflowRepository(New(pool))
	live, err := IssuePickupStatusLink(ctx, pool, a.ID, order.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := staff.RevokeStatusLink(ctx, b.ID, order.ID, now); !errors.Is(err, ErrNotFound) {
		t.Errorf("staff revoke of another business's order: got %v, want ErrNotFound", err)
	}
	if _, err := PickupStatusByToken(ctx, pool, a.ID, live, now); err != nil {
		t.Errorf("another business's revoke stopped the link: %v", err)
	}
	if stopped, err := staff.RevokeStatusLink(ctx, a.ID, order.ID, now); err != nil || !stopped {
		t.Errorf("staff revoke: stopped %t, err %v", stopped, err)
	}
	if _, err := PickupStatusByToken(ctx, pool, a.ID, live, now); !errors.Is(err, ErrStatusLink) {
		t.Errorf("forwarded link after staff revoke: got %v, want ErrStatusLink", err)
	}
	if stopped, err := staff.RevokeStatusLink(ctx, a.ID, order.ID, now); err != nil || stopped {
		t.Errorf("second staff revoke: stopped %t, err %v, want false and nil", stopped, err)
	}
	if _, err := staff.RevokeStatusLink(ctx, a.ID, order.ID+9999, now); !errors.Is(err, ErrNotFound) {
		t.Errorf("staff revoke of an unknown order: got %v, want ErrNotFound", err)
	}
	again, err := IssuePickupStatusLink(ctx, pool, a.ID, order.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PickupStatusByToken(ctx, pool, a.ID, again, now); err != nil {
		t.Errorf("recovered link after staff revoke: %v", err)
	}

	// Recovery matches the checkout email in any letter case, in its store only.
	code := domain.Order{Number: order.Number}.Code()
	id, to, err := FindPickupForRecovery(ctx, pool, a.ID, strings.ToLower(code), "ana@example.TEST")
	if err != nil || id != order.ID || to != "Ana@Example.test" {
		t.Errorf("recovery: id %d to %q err %v", id, to, err)
	}
	for name, args := range map[string][2]string{
		"wrong email": {code, "someone@example.test"},
		"wrong order": {"ORD-9999", "ana@example.test"},
		"junk code":   {"ORD-12x", "ana@example.test"},
	} {
		if _, _, err := FindPickupForRecovery(ctx, pool, a.ID, args[0], args[1]); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: got %v, want ErrNotFound", name, err)
		}
	}
	if _, _, err := FindPickupForRecovery(ctx, pool, b.ID, code, "ana@example.test"); !errors.Is(err, ErrNotFound) {
		t.Errorf("other store recovery: got %v, want ErrNotFound", err)
	}
}

func TestParseOrderCode(t *testing.T) {
	for in, want := range map[string]int{"ORD-0042": 42, "ord-42": 42, " 7 ": 7, "#12": 12, "": 0, "ORD-": 0, "ORD-0": 0, "12a": 0, "1234567890": 0} {
		got, ok := parseOrderCode(in)
		if ok != (want > 0) || (ok && got != want) {
			t.Errorf("parseOrderCode(%q) = %d, %t; want %d", in, got, ok, want)
		}
	}
}
