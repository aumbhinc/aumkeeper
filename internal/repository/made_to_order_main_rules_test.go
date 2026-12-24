package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// The stock form, shelf counts and first-sale tour leave a made-to-order
// dish alone: it has no stock to set, hold back or ask for.
func TestMadeToOrderHasNoStockToSetHoldOrAskFor(t *testing.T) {
	f := newPOSFixture(t, "mto-main-rules")
	ctx := context.Background()
	products := NewProductRepository(f.repos)
	if _, err := f.pool.Exec(ctx, `UPDATE products SET status = 'inactive' WHERE workspace_id = $1`, f.ws.ID); err != nil {
		t.Fatal(err)
	}
	dish, err := products.Create(ctx, domain.Product{WorkspaceID: f.ws.ID, SKU: "MTO-SOUP", Name: "Soup", Unit: "each",
		Price: 10, Cost: 3, Status: domain.ProductStatusActive, MadeToOrder: true}, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	stockFirst := func() int {
		tour, err := NewFirstSaleTourRepository(f.pool).Get(ctx, f.ws.ID, f.actor.ID)
		if err != nil {
			t.Fatal(err)
		}
		return tour.StockProduct
	}
	if id := stockFirst(); id != 0 {
		t.Errorf("the tour asks for stock of product %d, want none", id)
	}
	if _, err := products.SetStockOnce(ctx, f.ws.ID, dish.ID, 5, "made-to-order-set-stock-1", time.Time{}, domain.StockCorrection, "Counted", f.actor); !errors.Is(err, ErrStockNotTracked) {
		t.Errorf("setting a dish's stock: %v, want ErrStockNotTracked", err)
	}
	if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, dish.ID); n != 0 {
		t.Errorf("the dish has %d in stock", n)
	}
	// Ordered as a dish, then switched to counted stock: the open order
	// took nothing, so nothing of it is held back from a count.
	if _, err := f.orders.Create(ctx, domain.Order{WorkspaceID: f.ws.ID, WalkIn: true, OrderDate: f.day, CreatedBy: f.actor,
		Status: domain.OrderStatusOpen, Items: []domain.OrderItem{{ProductID: dish.ID, Quantity: 2}}}); err != nil {
		t.Fatal(err)
	}
	f.setMadeToOrder(t, dish.ID, false)
	held, err := HeldForOpenOrders(ctx, f.pool, f.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if held[dish.ID] != 0 {
		t.Errorf("%d held for an order that took no stock", held[dish.ID])
	}
	if id := stockFirst(); id != dish.ID {
		t.Errorf("the tour asks for stock of product %d, want the counted one, %d", id, dish.ID)
	}
}
