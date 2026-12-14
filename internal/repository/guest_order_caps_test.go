package repository

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestGuestOrderCaps checks the hourly online order limits (#552): per
// store, per email address across stores, that refused attempts hold no
// stock, that repeats of a placed checkout are still reported as repeats,
// and that orders older than an hour stop counting.
func TestGuestOrderCaps(t *testing.T) {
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

	type shop struct {
		ws      domain.Workspace
		slug    string
		product int
	}
	var shops []shop
	for _, slug := range []string{"caps-a", "caps-b"} {
		ws := newWorkspace(t, ctx, pool, slug+"@example.test")
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
			t.Fatal(err)
		}
		if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: slug, PickupAddress: "12 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		var product int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
			VALUES ($1, 'TEA', 'Tea', 10, 20, 'active', true, true, 10) RETURNING id`, ws.ID).Scan(&product); err != nil {
			t.Fatal(err)
		}
		shops = append(shops, shop{ws: ws, slug: slug, product: product})
	}
	a, b := shops[0], shops[1]
	caps := GuestOrderCaps{PerStorePerHour: 3, PerEmailPerHour: 2}

	n := 0
	place := func(s shop, email, token string) error {
		t.Helper()
		if token == "" {
			n++
			token = strings.Repeat(string(rune('a'+n)), 40)
		}
		_, err := CreateGuestPickup(ctx, pool, GuestPickup{
			WorkspaceID: s.ws.ID, Slug: s.slug, Name: "Ana Lee", Email: email, Phone: "555-0100",
			Token: token, ExpectedCents: 1000, UnitPrices: []int64{1000},
			Items: []domain.OrderItem{{ProductID: s.product, Quantity: 1}}, Caps: caps,
		})
		return err
	}
	stock := func(s shop) int {
		t.Helper()
		var q int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, s.product).Scan(&q); err != nil {
			t.Fatal(err)
		}
		return q
	}
	want := func(err, target error, what string) {
		t.Helper()
		if target == nil && err != nil || target != nil && !errors.Is(err, target) {
			t.Fatalf("%s: got %v, want %v", what, err, target)
		}
	}

	first := strings.Repeat("z", 40)
	want(place(a, "x@example.test", first), nil, "first order")
	want(place(a, "X@example.test", ""), nil, "second order, same address in other case")
	want(place(a, "x@example.test", ""), ErrEmailOrderLimit, "third order for the address at the same store")
	want(place(b, "x@example.test", ""), ErrEmailOrderLimit, "third order for the address at another store")
	var dup *ErrAlreadyPlaced
	if err := place(a, "x@example.test", first); !errors.As(err, &dup) {
		t.Fatalf("repeat of a placed checkout: got %v, want ErrAlreadyPlaced", err)
	}
	want(place(a, "y@example.test", ""), nil, "third order at the store")
	want(place(a, "z@example.test", ""), ErrStoreOrderLimit, "fourth order at the store")
	want(place(b, "z@example.test", ""), nil, "another store keeps its own limit")
	if got := stock(a); got != 17 {
		t.Fatalf("store A stock = %d, want 17 (refused orders hold nothing)", got)
	}
	if got := stock(b); got != 19 {
		t.Fatalf("store B stock = %d, want 19", got)
	}

	// An hour later the earlier orders no longer count.
	if _, err := pool.Exec(ctx, `UPDATE orders SET created_at = now() - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	want(place(a, "x@example.test", ""), nil, "order after the hour")

	// Without caps nothing is limited, as before.
	caps = GuestOrderCaps{}
	for range 4 {
		want(place(a, "w@example.test", ""), nil, "uncapped order")
	}
}
