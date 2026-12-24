package repository

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// besideSale runs write while a stand-in for a counter sale is half way: it
// holds the workspace row, as every sale does first, and only then takes
// the product. A write that locks the product before the workspace holds
// what the sale needs while it waits for what the sale has: a deadlock,
// and one of the two fails in front of the cashier. The result doesn't
// depend on timing: the sale moves on only once write is waiting for it.
func besideSale(t *testing.T, pool *pgxpool.Pool, ws, product int, write func() error) (saleErr, writeErr error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sale, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sale.Rollback(context.Background())
	var pid int
	if err := sale.QueryRow(ctx, `SELECT pg_backend_pid() FROM workspaces WHERE id = $1 FOR UPDATE`, ws).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- write() }()
	for waiting := false; !waiting; {
		select {
		case err := <-done:
			t.Fatalf("the write finished without waiting for the sale (err %v): it no longer touches the workspace, so this test proves nothing", err)
		case <-ctx.Done():
			t.Fatal("the write never waited for the sale")
		case <-time.After(5 * time.Millisecond):
		}
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if _, saleErr = sale.Exec(ctx, `SELECT 1 FROM products WHERE id = $1 FOR UPDATE`, product); saleErr == nil {
		saleErr = sale.Commit(ctx)
	} else {
		_ = sale.Rollback(ctx)
	}
	return saleErr, <-done
}

// TestProductWritesLockWorkspaceFirst (#1430): an owner setting an age
// limit, receiving a delivery, posting a stock count or cancelling an order
// while the counter is selling the same product waits its turn. Neither the
// sale nor the write fails.
func TestProductWritesLockWorkspaceFirst(t *testing.T) {
	f := newPOFixture(t, "lock-1430")
	ctx := context.Background()
	ws, owner := f.ws.ID, f.actor
	stock := func(p domain.Product) int {
		return f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, p.ID)
	}

	for i, tc := range []struct {
		name string
		// prepare returns the write to run beside the sale.
		prepare func(t *testing.T, p domain.Product) func() error
		stock   int // on hand afterwards, from 50
	}{
		{"age limit", func(t *testing.T, p domain.Product) func() error {
			age := 21
			return func() error {
				return SetProductMinAgeLogged(ctx, f.pool, ws, p.ID, &age, owner, "Age restriction set to 21 and over")
			}
		}, 50},
		{"delivery", func(t *testing.T, p domain.Product) func() error {
			cents := int64(300)
			return func() error {
				_, err := ReceiveStock(ctx, f.pool, ws, p.ID, ReceiptInput{Packs: 6, PackCostCents: &cents, Key: poKey("lock-delivery")}, owner)
				return err
			}
		}, 56},
		{"delivery on a purchase order", func(t *testing.T, p domain.Product) func() error {
			po := f.order(t, p, 8, 250)
			return func() error {
				_, err := f.receive(po, 8, poKey("lock-po"), owner)
				return err
			}
		}, 58},
		{"stock count", func(t *testing.T, p domain.Product) func() error {
			id, err := CreateStockCount(ctx, f.pool, ws, map[int]int{p.ID: 47}, "", poKey("lock-count"), -1, owner)
			if err != nil {
				t.Fatal(err)
			}
			return func() error { return PostStockCount(ctx, f.pool, ws, id, nil, owner) }
		}, 47},
		{"cancelled order", func(t *testing.T, p domain.Product) func() error {
			o, err := f.orders.Create(ctx, domain.Order{WorkspaceID: ws, OrderDate: f.day, CreatedBy: owner, Status: domain.OrderStatusOpen,
				WalkIn: true, ClientToken: poKey("lock-cancel"), Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 3}}})
			if err != nil {
				t.Fatal(err)
			}
			if got := stock(p); got != 47 {
				t.Fatalf("stock with 3 on order = %d, want 47", got)
			}
			return func() error { return f.orders.SetStatus(ctx, ws, o.ID, domain.OrderStatusCancelled) }
		}, 50},
		{"declined online pickup", func(t *testing.T, p domain.Product) func() error {
			slug := fmt.Sprintf("lock-1430-%d", ws)
			if _, err := f.pool.Exec(ctx, `INSERT INTO storefronts (workspace_id, slug, display_name, enabled, pickup_address) VALUES ($1, $2, $3, true, $4)`, ws, slug, "Lock order", "12 Main St"); err != nil {
				t.Fatal(err)
			}
			if err := SaveOnlinePublishing(ctx, f.pool, ws, p.ID, OnlinePublishing{Published: true, PriceCents: 500, Pickup: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := CreateGuestPickup(ctx, f.pool, GuestPickup{WorkspaceID: ws, Slug: slug, Name: "Test Shopper", Email: "shopper-lock@example.test", Phone: "555-0100",
				Token: strings.Repeat("L", 40), ExpectedCents: 1000, UnitPrices: []int64{500}, Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 2}}}); err != nil {
				t.Fatal(err)
			}
			order := f.count(t, `SELECT max(id)::int FROM orders WHERE workspace_id = $1`, ws)
			return func() error {
				_, err := NewPickupWorkflowRepository(f.repos).Transition(ctx, ws, order, PickupAction{Action: "decline", Reason: "Out of stock", EventKey: poKey("lock-decline"), Actor: owner})
				return err
			}
		}, 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := f.poProduct(t, fmt.Sprintf("LOCK-%d", i), 50, 0, 2)
			write := tc.prepare(t, p)
			saleErr, writeErr := besideSale(t, f.pool, ws, p.ID, write)
			if saleErr != nil {
				t.Errorf("the sale failed: %v", saleErr)
			}
			if writeErr != nil {
				t.Errorf("the write failed: %v", writeErr)
			}
			if got := stock(p); got != tc.stock {
				t.Errorf("stock = %d, want %d", got, tc.stock)
			}
		})
	}
}

// TestSalesRaceProductWrites is the same with real sales: every sale and
// every write lands, and the stock left matches both.
func TestSalesRaceProductWrites(t *testing.T) {
	f := newPOFixture(t, "race-1430")
	ctx := context.Background()
	ws, owner := f.ws.ID, f.actor
	p := f.poProduct(t, "RACE-1430", 100, 0, 2)
	const rounds = 20
	for round := range rounds {
		age := 18 + 3*(round%2)
		cents := int64(200)
		writes := map[string]func() error{
			"sale": func() error {
				_, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: ws, OrderDate: f.day, CreatedBy: owner, Status: domain.OrderStatusOpen,
					WalkIn: true, ClientToken: fmt.Sprintf("race-1430-%d", round), Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 1}}},
					[]domain.InvoicePayment{{Amount: 5, Method: domain.PayCash}}, owner.ID, f.day)
				return err
			},
			"age limit": func() error {
				return SetProductMinAgeLogged(ctx, f.pool, ws, p.ID, &age, owner, "Age restriction changed")
			},
			"delivery": func() error {
				_, err := ReceiveStock(ctx, f.pool, ws, p.ID, ReceiptInput{Packs: 2, PackCostCents: &cents, Key: poKey(fmt.Sprintf("race-%d", round))}, owner)
				return err
			},
		}
		var wg sync.WaitGroup
		for name, write := range writes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := write(); err != nil {
					t.Errorf("round %d: %s failed: %v", round, name, err)
				}
			}()
		}
		wg.Wait()
	}
	if got := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, p.ID); got != 100+rounds {
		t.Errorf("stock = %d, want %d", got, 100+rounds)
	}
	f.checkBooksBalance(t, f.ws, "after the races")
}
