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

// TestGuestPickupIntegration covers online pickup orders against a real
// database: the happy path, duplicate submits, a changed quote, a disabled
// storefront, and products from another workspace.
func TestGuestPickupIntegration(t *testing.T) {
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

	a := newWorkspace(t, ctx, pool, "pickup-a@example.test")
	b := newWorkspace(t, ctx, pool, "pickup-b@example.test")
	for _, ws := range []domain.Workspace{a, b} {
		// No tax, so the expected totals below are exact.
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := SaveStorefront(ctx, pool, a.ID, Storefront{WorkspaceID: a.ID, Slug: "shop-a", DisplayName: "Shop A", PickupAddress: "12 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	// Coffee lists at $12.00 in store and $10.00 for online pickup, 5 in stock.
	var coffee int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'COF', 'Coffee', 12, 5, 'active', true, true, 10) RETURNING id`, a.ID).Scan(&coffee); err != nil {
		t.Fatal(err)
	}
	var otherCoffee int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'COF', 'Coffee', 12, 5, 'active', true, true, 10) RETURNING id`, b.ID).Scan(&otherCoffee); err != nil {
		t.Fatal(err)
	}

	stock := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, coffee).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// pickup builds a submission for two coffees at the online price.
	pickup := func(token string, productID int, unitPrice, expected int64) GuestPickup {
		return GuestPickup{
			WorkspaceID:   a.ID,
			Slug:          "shop-a",
			Name:          "Ana Lee",
			Email:         token[:8] + "@example.test",
			Phone:         "555-0100",
			Token:         token,
			ExpectedCents: expected,
			ExpectedTax:   0,
			UnitPrices:    []int64{unitPrice},
			Items:         []domain.OrderItem{{ProductID: productID, Quantity: 2}},
		}
	}
	token := func(s string) string { return strings.Repeat(s, 40) }

	// Happy path: an open, unpaid, online pickup order that holds stock.
	order, err := CreateGuestPickup(ctx, pool, pickup(token("a"), coffee, 1000, 2000))
	if err != nil {
		t.Fatalf("place pickup order: %v", err)
	}
	if order.Status != domain.OrderStatusOpen {
		t.Errorf("status = %q, want open", order.Status)
	}
	var channel string
	if err := pool.QueryRow(ctx, `SELECT channel FROM orders WHERE id = $1`, order.ID).Scan(&channel); err != nil {
		t.Fatal(err)
	}
	if channel != domain.OrderChannelOnlinePickup {
		t.Errorf("channel = %q, want online_pickup", channel)
	}
	if got := domain.Cents(order.Total); got != 2000 {
		t.Errorf("total = %d cents, want 2000", got)
	}
	if got := stock(); got != 3 {
		t.Errorf("stock after order = %d, want 3", got)
	}

	// The same token again returns the order it already made.
	_, err = CreateGuestPickup(ctx, pool, pickup(token("a"), coffee, 1000, 2000))
	var placed *ErrAlreadyPlaced
	if !errors.As(err, &placed) || placed.ID != order.ID {
		t.Errorf("duplicate submit: got %v, want ErrAlreadyPlaced for order %d", err, order.ID)
	}
	if got := stock(); got != 3 {
		t.Errorf("stock after duplicate = %d, want 3 (no second hold)", got)
	}

	// A quote that no longer matches the price is refused and holds nothing.
	// The submitted unit price is $12.00, but the online price is $10.00.
	_, err = CreateGuestPickup(ctx, pool, pickup(token("b"), coffee, 1200, 2400))
	if !errors.Is(err, ErrQuoteChanged) {
		t.Errorf("changed price: got %v, want ErrQuoteChanged", err)
	}
	if got := stock(); got != 3 {
		t.Errorf("stock after changed quote = %d, want 3", got)
	}

	// A product from another workspace is not orderable through this store.
	_, err = CreateGuestPickup(ctx, pool, pickup(token("c"), otherCoffee, 1000, 2000))
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace's product: got %v, want ErrNotFound", err)
	}

	// The same email again is the same customer, whose record is unchanged.
	again := pickup(token("e"), coffee, 1000, 2000)
	again.Email, again.Name = strings.ToUpper(token("a")[:8])+"@example.test", "Someone Else"
	second, err := CreateGuestPickup(ctx, pool, again)
	if err != nil {
		t.Fatalf("repeat customer: %v", err)
	}
	if second.CustomerID != order.CustomerID {
		t.Errorf("customer = %d, want %d", second.CustomerID, order.CustomerID)
	}
	var name, notes string
	if err := pool.QueryRow(ctx, `SELECT c.first_name, o.notes FROM orders o JOIN customers c ON c.id = o.customer_id WHERE o.id = $1`, second.ID).Scan(&name, &notes); err != nil {
		t.Fatal(err)
	}
	if name != "Ana Lee" || !strings.Contains(notes, "Someone Else") {
		t.Errorf("name = %q, notes = %q", name, notes)
	}

	// A customer the owner set up is never linked by an unverified email:
	// the order gets its own guest record, flagged for the owner.
	if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 100 WHERE id = $1`, coffee); err != nil {
		t.Fatal(err)
	}
	var regular int
	if err := pool.QueryRow(ctx, `INSERT INTO customers (workspace_id, first_name, email, status, price_level)
		VALUES ($1, 'Wholesale Buyer', 'buyer@example.test', 'active', 'wholesale') RETURNING id`, a.ID).Scan(&regular); err != nil {
		t.Fatal(err)
	}
	impostor := pickup(token("f"), coffee, 1000, 2000)
	impostor.Email, impostor.Name = "Buyer@Example.test", "Not The Buyer"
	third, err := CreateGuestPickup(ctx, pool, impostor)
	if err != nil {
		t.Fatalf("order with an owner customer's email: %v", err)
	}
	if third.CustomerID == regular {
		t.Fatal("online order was linked to the owner's customer by unverified email")
	}
	var guestEmail string
	if err := pool.QueryRow(ctx, `SELECT c.email, o.notes FROM orders o JOIN customers c ON c.id = o.customer_id WHERE o.id = $1`, third.ID).Scan(&guestEmail, &notes); err != nil {
		t.Fatal(err)
	}
	if guestEmail != "" || !strings.Contains(notes, "Buyer@Example.test") || !strings.Contains(notes, "not linked") {
		t.Errorf("guest email = %q, notes = %q", guestEmail, notes)
	}
	var regularOrders int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM orders WHERE customer_id = $1`, regular).Scan(&regularOrders); err != nil || regularOrders != 0 {
		t.Errorf("owner's customer has %d orders (%v), want 0", regularOrders, err)
	}

	// An online customer the owner has since served at the counter is no
	// longer reused by email either.
	if _, err := pool.Exec(ctx, `UPDATE orders SET channel = 'counter' WHERE id = $1`, second.ID); err != nil {
		t.Fatal(err)
	}
	returning := pickup(token("g"), coffee, 1000, 2000)
	returning.Email = token("a")[:8] + "@example.test"
	fourth, err := CreateGuestPickup(ctx, pool, returning)
	if err != nil {
		t.Fatalf("returning customer after a counter order: %v", err)
	}
	if fourth.CustomerID == order.CustomerID {
		t.Error("customer with a counter order was reused by unverified email")
	}

	// With the storefront switched off, orders are refused.
	if _, err := pool.Exec(ctx, `UPDATE storefronts SET enabled = false WHERE workspace_id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	_, err = CreateGuestPickup(ctx, pool, pickup(token("d"), coffee, 1000, 2000))
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("disabled storefront: got %v, want ErrNotFound", err)
	}
}
