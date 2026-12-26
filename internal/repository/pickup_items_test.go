package repository

import (
	"slices"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

// The pickup list says what to make, sizes included, for this business only.
func TestPickupQueueListsItems(t *testing.T) {
	ctx, pool := domainTestPool(t)
	repo := NewPickupWorkflowRepository(New(pool))
	place := func(slug string) int {
		t.Helper()
		ws := newWorkspace(t, ctx, pool, slug+"-owner@example.test").ID
		if err := SaveStorefront(ctx, pool, ws, Storefront{WorkspaceID: ws, Slug: slug, DisplayName: "Kitchen", PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		var family int
		if err := pool.QueryRow(ctx, `INSERT INTO product_families (workspace_id, name) VALUES ($1, 'Chicken meal') RETURNING id`, ws).Scan(&family); err != nil {
			t.Fatal(err)
		}
		var items []domain.OrderItem
		for n, x := range [][2]string{{"Chicken meal", "3 pc"}, {"Fries <b>", ""}, {"Cola Large", "Large"}} {
			var id int
			if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price, family_id, variant)
				VALUES ($1, 'KIT-' || $2::int, $3, 5, 20, 'active', true, true, 5, CASE WHEN $4::text = '' THEN NULL ELSE $5::bigint END, $4::text) RETURNING id`,
				ws, n, x[0], x[1], family).Scan(&id); err != nil {
				t.Fatal(err)
			}
			items = append(items, domain.OrderItem{ProductID: id, Quantity: n + 1})
		}
		if _, err := CreateGuestPickup(ctx, pool, GuestPickup{WorkspaceID: ws, Slug: slug, Name: "Ana", Email: slug + "@example.test", Phone: "555-0100",
			Token: strings.Repeat(slug, 5)[:40], ExpectedCents: 3000, UnitPrices: []int64{500, 500, 500}, Items: items, Note: "No onions, nut allergy (" + slug + ")"}); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	first := place("kitchen-one")
	place("kitchen-two")
	queue, err := repo.Queue(ctx, first)
	if err != nil || len(queue) != 1 {
		t.Fatalf("%d orders, %v", len(queue), err)
	}
	if want := []string{"1 × Chicken meal (3 pc)", "2 × Fries <b>", "3 × Cola Large"}; !slices.Equal(queue[0].Items, want) {
		t.Errorf("%q, want %q", queue[0].Items, want)
	}
	if want := "No onions, nut allergy (kitchen-one)"; queue[0].Note != want {
		t.Errorf("note %q, want %q", queue[0].Note, want)
	}
	// Staff may edit the order's notes in a browser, which changes line ends.
	if _, err := pool.Exec(ctx, `UPDATE orders SET notes = replace(notes, E'\n', E'\r\n') || E'\r\nCalled back' WHERE workspace_id = $1`, first); err != nil {
		t.Fatal(err)
	}
	if queue, err = repo.Queue(ctx, first); err != nil || queue[0].Note != "No onions, nut allergy (kitchen-one)" {
		t.Errorf("after an edit: %+v, %v", queue, err)
	}
}
