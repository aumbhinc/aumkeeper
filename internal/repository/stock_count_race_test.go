package repository

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"aumkeeper/internal/domain"
)

// TestStockCountRacesSale is the stock-count half of #544: a count or
// write-off saved at the same moment as a counter sale of the same product
// must not deadlock, and the stock that is left must match both. Before
// AdjustStock locked the workspace first, as a sale does, one of the two
// was cancelled by the database most rounds.
func TestStockCountRacesSale(t *testing.T) {
	f := newPOSFixture(t, "count-544")
	ctx := context.Background()
	products := NewProductRepository(f.repos)
	ws := f.ws.ID
	owner := f.actor
	p, err := products.Create(ctx, domain.Product{WorkspaceID: ws, SKU: "COUNT-544", Name: "Counted item", Unit: "each",
		Price: 10, Cost: 4, StockQuantity: 50, Status: domain.ProductStatusActive}, owner)
	if err != nil {
		t.Fatal(err)
	}
	stock := func() int {
		t.Helper()
		var n int
		if err := f.pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE workspace_id=$1 AND id=$2`, ws, p.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for round := range 20 {
		before := stock()
		var wg sync.WaitGroup
		var countErr, saleErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			// Damage write-off of one unit, as the stock page saves it.
			_, countErr = products.AdjustStock(ctx, ws, p.ID, -1, nil, domain.StockDamaged, "dropped", owner)
		}()
		go func() {
			defer wg.Done()
			_, saleErr = f.orders.CreateSale(ctx, domain.Order{WorkspaceID: ws, OrderDate: f.day, CreatedBy: owner, Status: domain.OrderStatusOpen,
				WalkIn: true, ClientToken: fmt.Sprintf("count-544-%d", round), Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 1}}},
				[]domain.InvoicePayment{{Amount: 10, Method: domain.PayCash}}, owner.ID, f.day)
		}()
		wg.Wait()
		if countErr != nil {
			t.Fatalf("round %d: write-off failed beside a sale: %v", round, countErr)
		}
		if saleErr != nil {
			t.Fatalf("round %d: sale failed beside a write-off: %v", round, saleErr)
		}
		if got := stock(); got != before-2 {
			t.Fatalf("round %d: stock %d -> %d, want %d", round, before, got, before-2)
		}
	}
	// A full count (set to a number) raced with a sale: both land and the
	// count is either applied after the sale or the sale comes off the count.
	before := stock()
	var wg sync.WaitGroup
	var countErr, saleErr error
	set := 5
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, countErr = products.AdjustStock(ctx, ws, p.ID, 0, &set, domain.StockCorrection, "shelf count", owner)
	}()
	go func() {
		defer wg.Done()
		_, saleErr = f.orders.CreateSale(ctx, domain.Order{WorkspaceID: ws, OrderDate: f.day, CreatedBy: owner, Status: domain.OrderStatusOpen,
			WalkIn: true, ClientToken: "count-544-full", Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 1}}},
			[]domain.InvoicePayment{{Amount: 10, Method: domain.PayCash}}, owner.ID, f.day)
	}()
	wg.Wait()
	if countErr != nil || saleErr != nil {
		t.Fatalf("full count beside a sale: count %v, sale %v", countErr, saleErr)
	}
	if got := stock(); got != set && got != set-1 {
		t.Fatalf("after count of %d and a sale from %d: stock %d", set, before, got)
	}
}
