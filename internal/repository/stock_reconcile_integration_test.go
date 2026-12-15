package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Counter and online pickup orders share one stock check (#527): racing
// two guests and a cashier for the last unit gives one winner; a refused
// multi-line order changes nothing; retries take stock once; cancelling
// puts it back once; and stock always reconciles with its movements.
func TestStockReconcilesAcrossCounterAndPickup(t *testing.T) {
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
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	ws := newWorkspace(t, ctx, pool, "stock-"+suffix+"@example.test")
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	slug := "stock-" + suffix
	if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: "Stock", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	product := func(sku string, qty int) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
			VALUES ($1, $2, $2, 5, 0, 'active', true, true, 5) RETURNING id`, ws.ID, sku).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if qty > 0 {
			// Opening stock is a movement too, so stock reconciles from zero.
			if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = $2 WHERE id = $1`, id, qty); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason) VALUES ($1, $2, $3, $3, 'opening')`, ws.ID, id, qty); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	last := product("LAST", 1)
	bread := product("BREAD", 3)
	orders := NewOrderRepository(New(pool))
	counter := func(items ...domain.OrderItem) (domain.Order, error) {
		return orders.Create(ctx, domain.Order{WorkspaceID: ws.ID, WalkIn: true, Status: domain.OrderStatusOpen, OrderDate: time.Now(), Items: items})
	}
	tokens := 0
	guest := func(items []domain.OrderItem, token string) (domain.Order, error) {
		g := GuestPickup{WorkspaceID: ws.ID, Slug: slug, Name: "Guest", Email: "guest-" + suffix + "@example.test", Phone: "555-0100", Token: token}
		for _, it := range items {
			g.Items = append(g.Items, it)
			g.UnitPrices = append(g.UnitPrices, 500)
			g.ExpectedCents += 500 * int64(it.Quantity)
		}
		return CreateGuestPickup(ctx, pool, g)
	}
	newToken := func() string { tokens++; return fmt.Sprintf("stock-reconcile-checkout-token-%s-%03d", suffix, tokens) }
	stock := func(id int) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// reconciled checks that stock equals the sum of its movements, and
	// that every sale and cancellation movement names its order.
	reconciled := func(what string) {
		t.Helper()
		var bad int
		if err := pool.QueryRow(ctx, `
			SELECT count(*) FROM products p
			WHERE p.workspace_id = $1 AND p.stock_quantity <> COALESCE((SELECT SUM(change) FROM stock_movements m WHERE m.product_id = p.id), 0)`, ws.ID).Scan(&bad); err != nil {
			t.Fatal(err)
		}
		var orphan int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM stock_movements WHERE workspace_id = $1 AND reason IN ('sale', 'cancelled') AND order_id IS NULL`, ws.ID).Scan(&orphan); err != nil {
			t.Fatal(err)
		}
		if bad != 0 || orphan != 0 {
			t.Errorf("%s: %d products don't match their movements, %d sale movements without an order", what, bad, orphan)
		}
	}
	reconciled("opening")

	// Two guests and a cashier race for the last unit.
	var wg sync.WaitGroup
	errs := make([]error, 3)
	start := make(chan struct{})
	one := []domain.OrderItem{{ProductID: last, Quantity: 1}}
	tok1, tok2 := newToken(), newToken()
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			switch i {
			case 0:
				_, errs[i] = guest(one, tok1)
			case 1:
				_, errs[i] = guest(one, tok2)
			default:
				_, errs[i] = orders.Create(ctx, domain.Order{WorkspaceID: ws.ID, WalkIn: true, Status: domain.OrderStatusOpen, OrderDate: time.Now(), Items: one})
			}
		}(i)
	}
	close(start)
	wg.Wait()
	winners := 0
	for _, err := range errs {
		var short *ErrInsufficientStock
		switch {
		case err == nil:
			winners++
		case errors.As(err, &short):
			if short.Product != "LAST" || short.Available != 0 {
				t.Errorf("refusal should name the product and what's left: %+v", short)
			}
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if winners != 1 || stock(last) != 0 {
		t.Fatalf("last unit: %d winners, stock %d; want 1 and 0", winners, stock(last))
	}
	reconciled("after the race")

	// A multi-line order short on one line changes nothing at all.
	if _, err := guest([]domain.OrderItem{{ProductID: bread, Quantity: 2}, {ProductID: last, Quantity: 1}}, newToken()); err == nil {
		t.Fatal("an order short on one line should be refused")
	}
	if _, err := counter(domain.OrderItem{ProductID: bread, Quantity: 2}, domain.OrderItem{ProductID: last, Quantity: 1}); err == nil {
		t.Fatal("a counter sale short on one line should be refused")
	}
	if stock(bread) != 3 {
		t.Fatalf("a refused order took stock: bread %d", stock(bread))
	}

	// Retrying a submit (same checkout token) takes stock once.
	retry := newToken()
	placed, err := guest([]domain.OrderItem{{ProductID: bread, Quantity: 2}}, retry)
	if err != nil {
		t.Fatal(err)
	}
	var again *ErrAlreadyPlaced
	if _, err := guest([]domain.OrderItem{{ProductID: bread, Quantity: 2}}, retry); !errors.As(err, &again) || again.ID != placed.ID {
		t.Fatalf("retried submit: %v", err)
	}
	if stock(bread) != 1 {
		t.Fatalf("retry took stock twice: bread %d", stock(bread))
	}

	// Cancelling (an online pickup is declined, #760) puts stock back
	// exactly once; a second decline is refused.
	if err := orders.SetStatus(ctx, ws.ID, placed.ID, domain.OrderStatusCancelled); !errors.Is(err, ErrPickupDeclineRequired) {
		t.Fatalf("cancel outside the decline contract: %v", err)
	}
	pickups := NewPickupWorkflowRepository(New(pool))
	if _, err := pickups.Transition(ctx, ws.ID, placed.ID, PickupAction{Action: "decline", Version: 0, EventKey: "reconcile-decline-" + suffix, Reason: "Out of bread"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pickups.Transition(ctx, ws.ID, placed.ID, PickupAction{Action: "decline", Version: 1, EventKey: "reconcile-again-" + suffix, Reason: "Again"}); !errors.Is(err, ErrStatusChange) {
		t.Fatalf("second decline: %v", err)
	}
	if stock(bread) != 3 {
		t.Fatalf("cancel restocked wrongly: bread %d", stock(bread))
	}
	// An online pickup can't be fulfilled outside the pickup queue, so no
	// path takes its stock a second time.
	other, err := guest([]domain.OrderItem{{ProductID: bread, Quantity: 1}}, newToken())
	if err != nil {
		t.Fatal(err)
	}
	if err := orders.SetStatus(ctx, ws.ID, other.ID, domain.OrderStatusFulfilled); !errors.Is(err, ErrPickupHandoffRequired) {
		t.Fatalf("fulfilling a pickup from Orders: %v", err)
	}
	if stock(bread) != 2 {
		t.Fatalf("bread %d, want 2", stock(bread))
	}
	reconciled("after retries and cancellations")

	// Each order's movements add up to exactly what it holds now.
	var mismatched int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM orders o
		WHERE o.workspace_id = $1 AND
		  COALESCE((SELECT -SUM(change) FROM stock_movements m WHERE m.order_id = o.id), 0) <>
		  CASE WHEN o.status = 'cancelled' THEN 0
		       ELSE COALESCE((SELECT SUM(quantity * pack_units) FROM order_items i WHERE i.order_id = o.id), 0) END`, ws.ID).Scan(&mismatched); err != nil {
		t.Fatal(err)
	}
	if mismatched != 0 {
		t.Errorf("%d orders hold a different amount of stock than they sold", mismatched)
	}
}
