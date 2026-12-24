package repository

import (
	"context"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestStorefrontReadinessIntegration(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "ready@example.test")
	other := newWorkspace(t, ctx, pool, "other@example.test")
	check := func(r StorefrontReadiness, key string) StorefrontCheck {
		t.Helper()
		for _, c := range r.Checks {
			if c.Key == key {
				return c
			}
		}
		t.Fatalf("no check %q", key)
		return StorefrontCheck{}
	}

	// No store yet: nothing is done, and it is not ready.
	r, err := LoadStorefrontReadiness(ctx, pool, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Ready() || check(r, "name").Done || r.DoneCount() != 0 || r.TotalCount() != 6 {
		t.Fatalf("no store: ready=%v done=%d/%d", r.Ready(), r.DoneCount(), r.TotalCount())
	}

	// A live store with a name but no address, contact, hours or products:
	// what G Mart looked like on 16 Dec 2026.
	s := Storefront{WorkspaceID: ws.ID, Slug: "ready-shop", DisplayName: "Ready Shop", Enabled: true}
	if err := SaveStorefront(ctx, pool, ws.ID, s); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`UPDATE storefronts SET enabled = true WHERE workspace_id = $1`, ws.ID)
	r, err = LoadStorefrontReadiness(ctx, pool, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]bool{"name": true, "address": false, "contact": false, "hours": false, "products": false, "logo": false, "live": true} {
		if got := check(r, key).Done; got != want {
			t.Errorf("%s: done=%v, want %v", key, got, want)
		}
	}
	if r.Ready() || r.Next().Key != "address" {
		t.Errorf("want not ready with address next, got ready=%v next=%v", r.Ready(), r.Next())
	}

	// Products: a 1-cent price and a price below cost are flagged, a normal
	// price is not, and nothing is changed. Another business's products
	// never appear.
	add := func(workspace int, sku, name string, price, cost float64, stock int) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity, online_published, online_price, online_pickup)
			VALUES ($1, $2, $3, $4, $5, $6, true, $4, true) RETURNING id`, workspace, sku, name, price, cost, stock).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	penny := add(ws.ID, "A1", "Arizona drink", 0.01, 0, 5)
	under := add(ws.ID, "A2", "Mug", 3.00, 4.50, 1)
	add(ws.ID, "A3", "Coffee", 4.50, 1.20, 10)
	add(other.ID, "B1", "Other shop penny", 0.01, 0, 5)

	// Address, contact and hours.
	s.PickupAddress, s.PublicPhone = "12 Main St", "555-0100"
	if err := SaveStorefront(ctx, pool, ws.ID, s); err != nil {
		t.Fatal(err)
	}
	if err := SavePickupSchedule(ctx, pool, ws.ID, []domain.PickupInterval{{Weekday: time.Monday, Opens: 9 * 60, Closes: 17 * 60}}, 15, 30); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE storefronts SET enabled = true WHERE workspace_id = $1`, ws.ID)

	r, err = LoadStorefrontReadiness(ctx, pool, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Ready() || r.DoneCount() != r.TotalCount() {
		t.Fatalf("all required done: ready=%v %d/%d checks=%+v", r.Ready(), r.DoneCount(), r.TotalCount(), r.Checks)
	}
	if n := r.Next(); n == nil || n.Required {
		t.Errorf("next should be a recommended item (logo), got %+v", n)
	}
	if len(r.Warnings) != 2 || r.Warnings[0].ProductID != penny || r.Warnings[0].Reason != "unusually low" ||
		r.Warnings[1].ProductID != under || r.Warnings[1].Reason != "below what it costs you" || r.Warnings[1].CostCents != 450 {
		t.Fatalf("warnings: %+v", r.Warnings)
	}
	var price float64
	if err := pool.QueryRow(ctx, `SELECT online_price FROM products WHERE id = $1`, penny).Scan(&price); err != nil || price != 0.01 {
		t.Fatalf("the flagged price must not change: %v %v", price, err)
	}

	// With tax inside the price (#1339), cost is compared with the price less
	// that tax: 113 with 13% in it keeps 100.
	loses := add(ws.ID, "A4", "Kettle", 113, 105, 1)
	add(ws.ID, "A5", "Pan", 113, 100, 1) // keeps exactly its cost
	warned := func(inclusive bool) bool {
		t.Helper()
		exec(`UPDATE workspaces SET sales_tax_rate = 13, prices_include_tax = $2 WHERE id = $1`, ws.ID, inclusive)
		r, err := LoadStorefrontReadiness(ctx, pool, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range r.Warnings {
			if w.ProductID != loses {
				if w.ProductID != penny && w.ProductID != under {
					t.Errorf("inclusive %v: unexpected warning %+v", inclusive, w)
				}
				continue
			}
			if w.Reason != "below what it costs you" || w.PriceCents != 11300 || w.CostCents != 10500 {
				t.Errorf("warning: %+v", w)
			}
			return true
		}
		return false
	}
	if !warned(true) {
		t.Error("price 113 with 13% inside, cost 105: want a warning")
	}
	if warned(false) {
		t.Error("price 113 before tax, cost 105: want no warning")
	}

	// Out of stock everywhere: products is not done.
	exec(`UPDATE products SET stock_quantity = 0 WHERE workspace_id = $1`, ws.ID)
	if r, err = LoadStorefrontReadiness(ctx, pool, ws.ID); err != nil || check(r, "products").Done {
		t.Fatalf("no stock: products done=%v err=%v", check(r, "products").Done, err)
	}
}
