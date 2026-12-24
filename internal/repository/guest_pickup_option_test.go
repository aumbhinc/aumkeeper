package repository

import (
	"context"
	"os"
	"strings"
	"testing"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// #1501: the size or option a shopper chose is on the order line, so the
// owner's email and the order say which one to pack.
func TestGuestPickupKeepsChosenOption(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "pickup-option@example.test")
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: "option-shop", DisplayName: "Option Shop", PickupAddress: "12 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var family int64
	if err := pool.QueryRow(ctx, `INSERT INTO product_families (workspace_id, name) VALUES ($1, 'Wrap shirt') RETURNING id`, ws.ID).Scan(&family); err != nil {
		t.Fatal(err)
	}
	var items []domain.OrderItem
	for _, size := range []string{"M", "", "XL"} {
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price, family_id, variant)
			VALUES ($1, 'OPT-' || $2::text, CASE $2::text WHEN '' THEN 'Scarf' WHEN 'XL' THEN 'Wrap shirt XL' ELSE 'Wrap shirt' END, 20, 5, 'active', true, true, 20,
				CASE WHEN $2::text = '' THEN NULL ELSE $3::bigint END, $2::text) RETURNING id`, ws.ID, size, family).Scan(&id); err != nil {
			t.Fatal(err)
		}
		items = append(items, domain.OrderItem{ProductID: id, Quantity: 1})
	}
	o, err := CreateGuestPickup(ctx, pool, GuestPickup{WorkspaceID: ws.ID, Slug: "option-shop", Name: "Ana Lee", Email: "ana-option@example.test", Phone: "555-0100",
		Token: strings.Repeat("option", 7)[:40], ExpectedCents: 6000, UnitPrices: []int64{2000, 2000, 2000}, Items: items})
	if err != nil {
		t.Fatal(err)
	}
	var names string
	if err := pool.QueryRow(ctx, `SELECT string_agg(name, '|' ORDER BY id) FROM order_items WHERE order_id = $1`, o.ID).Scan(&names); err != nil {
		t.Fatal(err)
	}
	if names != "Wrap shirt (M)|Scarf|Wrap shirt XL" || o.Items[0].Name != "Wrap shirt (M)" {
		t.Errorf("order lines = %q, returned %q", names, o.Items[0].Name)
	}
}
