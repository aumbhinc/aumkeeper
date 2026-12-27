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

// Made-to-order products (#1158) sell without tracking stock; tracked
// products behave exactly as before. Integration test: needs
// TEST_DATABASE_URL pointing at a disposable database with migrations applied.
func TestMadeToOrderIntegration(t *testing.T) {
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
	a := newWorkspace(t, ctx, pool, "mto-a@example.test")
	b := newWorkspace(t, ctx, pool, "mto-b@example.test")
	for _, ws := range []domain.Workspace{a, b} {
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := SaveStorefront(ctx, pool, a.ID, Storefront{WorkspaceID: a.ID, Slug: "mto-shop", DisplayName: "MTO Shop", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	repos := New(pool)
	actor := domain.User{ID: a.CreatedBy}
	products := NewProductRepository(repos)
	orders := NewOrderRepository(repos)

	// A dish made to order, with no stock, and a tracked item with 5.
	dish, err := products.Create(ctx, domain.Product{WorkspaceID: a.ID, SKU: "DISH", Name: "Pad thai", Unit: "each", Price: 10, Cost: 3,
		Status: domain.ProductStatusActive, MadeToOrder: true}, actor)
	if err != nil {
		t.Fatal(err)
	}
	tracked, err := products.Create(ctx, domain.Product{WorkspaceID: a.ID, SKU: "CAN", Name: "Canned drink", Unit: "each", Price: 2,
		StockQuantity: 5, Status: domain.ProductStatusActive}, actor)
	if err != nil {
		t.Fatal(err)
	}
	got, err := products.Get(ctx, a.ID, dish.ID)
	if err != nil || !got.MadeToOrder {
		t.Fatalf("dish not stored as made to order: %+v, err %v", got, err)
	}
	if got, err := products.Get(ctx, a.ID, tracked.ID); err != nil || got.MadeToOrder {
		t.Fatalf("tracked product changed: %+v, err %v", got, err)
	}
	stock := func(id int) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	movements := func(id int) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM stock_movements WHERE product_id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if movements(dish.ID) != 0 || stock(dish.ID) != 0 {
		t.Fatal("a made-to-order product starts with no stock and no movements")
	}
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)

	// Counter sale of a dish with stock 0 succeeds, and stock stays 0.
	sale, err := orders.CreateSale(ctx, domain.Order{
		WorkspaceID: a.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: dish.ID, Quantity: 3}},
	}, []domain.InvoicePayment{{Amount: 30, Method: domain.PayCash}}, actor.ID, day)
	if err != nil {
		t.Fatalf("counter sale of a made-to-order product: %v", err)
	}
	if stock(dish.ID) != 0 || movements(dish.ID) != 0 {
		t.Fatalf("sale moved stock: stock=%d movements=%d", stock(dish.ID), movements(dish.ID))
	}

	// A refund with restock leaves its stock alone.
	full, err := orders.Get(ctx, a.ID, sale.ID)
	if err != nil {
		t.Fatal(err)
	}
	request := domain.SaleReversal{
		Token: "mto-refund-token", Kind: domain.SaleRefund, Date: day, Reason: "Customer return", Quote: true,
		Items: map[int]domain.ReturnItem{full.Items[0].ID: {Quantity: 3, Restock: true}},
	}
	quote, err := orders.ReverseSale(ctx, a.ID, sale.ID, actor, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Quote, request.Confirmation = false, quote.Confirmation
	if _, err := orders.ReverseSale(ctx, a.ID, sale.ID, actor, request); err != nil {
		t.Fatalf("refund of a made-to-order sale: %v", err)
	}
	if stock(dish.ID) != 0 || movements(dish.ID) != 0 {
		t.Fatalf("refund restocked a made-to-order product: stock=%d movements=%d", stock(dish.ID), movements(dish.ID))
	}

	// Cancelling an open order leaves its stock alone too.
	open, err := orders.Create(ctx, domain.Order{WorkspaceID: a.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: dish.ID, Quantity: 4}}})
	if err != nil {
		t.Fatalf("open order of a made-to-order product: %v", err)
	}
	if err := orders.SetStatus(ctx, a.ID, open.ID, domain.OrderStatusCancelled); err != nil {
		t.Fatal(err)
	}
	if stock(dish.ID) != 0 || movements(dish.ID) != 0 {
		t.Fatalf("cancel restored a made-to-order product: stock=%d movements=%d", stock(dish.ID), movements(dish.ID))
	}

	// Its stock cannot be adjusted, counted or received.
	if _, err := products.AdjustStock(ctx, a.ID, dish.ID, 5, nil, domain.StockReceived, "", actor); !errors.Is(err, ErrStockNotTracked) {
		t.Fatalf("adjust made-to-order stock: got %v", err)
	}
	counts, err := CountableProducts(ctx, pool, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range counts {
		if p.ID == dish.ID {
			t.Fatal("a made-to-order product must not be on the stock count")
		}
	}

	// Tracked products behave exactly as before: oversell refused, sale
	// deducts, cancel restores.
	_, err = orders.Create(ctx, domain.Order{WorkspaceID: a.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: tracked.ID, Quantity: 6}}})
	var short *ErrInsufficientStock
	if !errors.As(err, &short) || short.Available != 5 {
		t.Fatalf("tracked oversell: got %v", err)
	}
	two, err := orders.Create(ctx, domain.Order{WorkspaceID: a.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: tracked.ID, Quantity: 2}}})
	if err != nil || stock(tracked.ID) != 3 {
		t.Fatalf("tracked sale: err %v stock %d", err, stock(tracked.ID))
	}
	if err := orders.SetStatus(ctx, a.ID, two.ID, domain.OrderStatusCancelled); err != nil || stock(tracked.ID) != 5 {
		t.Fatalf("tracked cancel: err %v stock %d", err, stock(tracked.ID))
	}

	// A mixed order takes stock only for the tracked line.
	if _, err := orders.Create(ctx, domain.Order{WorkspaceID: a.ID, WalkIn: true, OrderDate: day, CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: dish.ID, Quantity: 2}, {ProductID: tracked.ID, Quantity: 1}}}); err != nil {
		t.Fatalf("mixed order: %v", err)
	}
	if stock(dish.ID) != 0 || stock(tracked.ID) != 4 || movements(dish.ID) != 0 {
		t.Fatalf("mixed order: dish=%d tracked=%d dish movements=%d", stock(dish.ID), stock(tracked.ID), movements(dish.ID))
	}

	// Online pickup: publish the dish and take an order for it.
	if _, err := pool.Exec(ctx, `UPDATE products SET online_published = true, online_pickup = true, online_price = 10 WHERE id = $1`, dish.ID); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("m", 40)
	pickup, err := CreateGuestPickup(ctx, pool, GuestPickup{
		WorkspaceID: a.ID, Slug: "mto-shop", Name: "Ana Lee", Email: "ana-mto@example.test", Phone: "555-0100", Token: token,
		ExpectedCents: 2000, UnitPrices: []int64{1000}, Items: []domain.OrderItem{{ProductID: dish.ID, Quantity: 2}},
	})
	if err != nil {
		t.Fatalf("online pickup order of a made-to-order product: %v", err)
	}
	if stock(dish.ID) != 0 || movements(dish.ID) != 0 {
		t.Fatalf("pickup order held stock: stock=%d movements=%d", stock(dish.ID), movements(dish.ID))
	}
	// Declining it returns nothing to stock either.
	if _, err := NewPickupWorkflowRepository(repos).Transition(ctx, a.ID, pickup.ID,
		PickupAction{Action: "decline", Version: 0, EventKey: "mto-decline-key-0001", Reason: "Kitchen closed", Actor: actor}); err != nil {
		t.Fatalf("decline: %v", err)
	}
	if stock(dish.ID) != 0 || movements(dish.ID) != 0 {
		t.Fatalf("decline restocked: stock=%d movements=%d", stock(dish.ID), movements(dish.ID))
	}

	// The storefront shows it as available, and readiness counts it.
	store, err := PublicStorefront(ctx, pool, "mto-shop")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := PublicCatalog(ctx, pool, store, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog) != 1 || catalog[0].ID != dish.ID || !catalog[0].InStock {
		t.Fatalf("storefront catalog: %+v", catalog)
	}
	ready, err := LoadStorefrontReadiness(ctx, pool, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	productsDone := func(r StorefrontReadiness) bool {
		for _, c := range r.Checks {
			if c.Key == "products" {
				return c.Done
			}
		}
		t.Fatal("no products check")
		return false
	}
	if !productsDone(ready) {
		t.Fatal("readiness should count a made-to-order product as available online")
	}

	// Reorder alerts and the stock value leave it out.
	if _, err := pool.Exec(ctx, `UPDATE products SET reorder_level = 3 WHERE id = $1`, dish.ID); err != nil {
		t.Fatal(err)
	}
	suggestions, err := ReorderSuggestions(ctx, pool, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range suggestions {
		if s.ProductID == dish.ID {
			t.Fatal("a made-to-order product must not be suggested for reorder")
		}
	}

	// Tenant isolation: workspace B cannot sell, adjust or edit A's dish,
	// and its own tracked product with no stock is still not available.
	if _, err := orders.Create(ctx, domain.Order{WorkspaceID: b.ID, WalkIn: true, OrderDate: day, CreatedBy: domain.User{ID: b.CreatedBy}, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: dish.ID, Quantity: 1}}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace sold A's dish: got %v", err)
	}
	if _, err := products.AdjustStock(ctx, b.ID, dish.ID, 5, nil, domain.StockReceived, "", domain.User{ID: b.CreatedBy}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace adjusted A's dish: got %v", err)
	}
	other, err := products.Create(ctx, domain.Product{WorkspaceID: b.ID, SKU: "SOUP", Name: "Soup", Unit: "each", Price: 5, Status: domain.ProductStatusActive}, domain.User{ID: b.CreatedBy})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := orders.Create(ctx, domain.Order{WorkspaceID: b.ID, WalkIn: true, OrderDate: day, CreatedBy: domain.User{ID: b.CreatedBy}, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: other.ID, Quantity: 1}}}); !errors.As(err, &short) {
		t.Fatalf("a tracked product with no stock must still refuse: got %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET online_published = true, online_pickup = true, online_price = 5 WHERE id = $1`, other.ID); err != nil {
		t.Fatal(err)
	}
	readyB, err := LoadStorefrontReadiness(ctx, pool, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if productsDone(readyB) {
		t.Fatal("a tracked product with no stock must not make the store ready")
	}
	if stock(dish.ID) != 0 {
		t.Fatalf("A's dish stock changed: %d", stock(dish.ID))
	}
}
