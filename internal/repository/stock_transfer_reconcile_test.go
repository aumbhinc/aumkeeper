package repository

// #544 against a real database: stock moved between a business's
// locations reconciles. Transfers here are instant (no in-transit state, no
// separate receipt, no cancel), so the scenario drives what the app has:
// TransferStock for the move, AdjustStock for a shortage written off with a
// reason, and CreateSale for selling. A second business with its own
// location and stock sits alongside the whole time and must never change.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"aumkeeper/internal/domain"
)

func TestTransferReconcileAcrossLocations(t *testing.T) {
	f := newPOSFixture(t, "transfer-544")
	ctx := context.Background()
	products := NewProductRepository(f.repos)
	ws := f.ws.ID
	owner := f.actor
	const cost = 4.0 // per unit; valuation is quantity x cost
	newProduct := func(w domain.Workspace, sku string, qty int) domain.Product {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: w.ID, SKU: sku, Name: "Item " + sku, Unit: "each",
			Price: 10, Cost: cost, StockQuantity: qty, Status: domain.ProductStatusActive}, domain.User{ID: w.CreatedBy})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	transfer := func(w, id int, from, to int64, name string, n int, by domain.User) error {
		p, err := products.Get(ctx, w, id)
		if err != nil {
			return err
		}
		return TransferStock(ctx, f.pool, w, id, Transfer{From: from, To: to, NewLocation: name, Quantity: n, Version: p.UpdatedAt}, by)
	}

	// The other tenant: its own product, location and stock.
	theirs := newProduct(f.other, "THEIRS", 7)
	theirUser := domain.User{ID: f.other.CreatedBy}
	if err := transfer(f.other.ID, theirs.ID, 0, 0, "Their shop", 5, theirUser); err != nil {
		t.Fatal(err)
	}
	var theirShop int64
	if err := f.pool.QueryRow(ctx, `SELECT id FROM stock_locations WHERE workspace_id=$1`, f.other.ID).Scan(&theirShop); err != nil {
		t.Fatal(err)
	}
	otherState := func() string {
		t.Helper()
		var s string
		if err := f.pool.QueryRow(ctx, `SELECT format('%s|%s|%s|%s',
			(SELECT string_agg(id||':'||stock_quantity||':'||cost, ',' ORDER BY id) FROM products WHERE workspace_id=$1),
			(SELECT string_agg(product_id||':'||location_id||':'||quantity, ',' ORDER BY product_id, location_id) FROM location_stock WHERE workspace_id=$1),
			(SELECT string_agg(id||':'||name, ',' ORDER BY id) FROM stock_locations WHERE workspace_id=$1),
			(SELECT count(*) FROM stock_movements WHERE workspace_id=$1))`, f.other.ID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	otherBefore := otherState()

	item := newProduct(f.ws, "MOVE", 10)
	id := item.ID

	// balances reads the per-location view the product page shows and the
	// consolidated total, checks they agree in units and in value, and
	// returns quantity by location name.
	balances := func() map[string]int {
		t.Helper()
		p, err := products.Get(ctx, ws, id)
		if err != nil {
			t.Fatal(err)
		}
		bins, err := LocationBalances(ctx, f.pool, p)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int{}
		sum, value := 0, 0.0
		for _, b := range bins {
			if b.Quantity < 0 {
				t.Fatalf("negative stock at %s: %+v", b.Name, bins)
			}
			out[b.Name] = b.Quantity
			sum += b.Quantity
			value += float64(b.Quantity) * p.Cost
		}
		if sum != p.StockQuantity {
			t.Fatalf("locations add up to %d, consolidated total is %d: %+v", sum, p.StockQuantity, bins)
		}
		if value != float64(p.StockQuantity)*p.Cost || p.Cost != cost {
			t.Fatalf("valuation: per-location %.2f, consolidated %.2f (cost %.4f)", value, float64(p.StockQuantity)*p.Cost, p.Cost)
		}
		return out
	}
	expect := func(step string, want map[string]int) {
		t.Helper()
		got := balances()
		for name, n := range want {
			if got[name] != n {
				t.Fatalf("%s: got %v, want %v", step, got, want)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("%s: locations %v, want %v", step, got, want)
		}
	}
	// ledger counts everything a sale writes; a transfer must leave it alone.
	ledger := func() string {
		t.Helper()
		var s string
		if err := f.pool.QueryRow(ctx, `SELECT format('orders=%s invoices=%s payments=%s journals=%s lines=%s movements=%s',
			(SELECT count(*) FROM orders WHERE workspace_id=$1),
			(SELECT count(*) FROM invoices WHERE workspace_id=$1),
			(SELECT count(*) FROM invoice_payments WHERE workspace_id=$1),
			(SELECT count(*) FROM accounting_journals WHERE workspace_id=$1),
			(SELECT count(*) FROM accounting_lines WHERE workspace_id=$1),
			(SELECT count(*) FROM stock_movements WHERE workspace_id=$1))`, ws).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	move := func(from, to int64, name string, n int) error {
		t.Helper()
		before := ledger()
		err := transfer(ws, id, from, to, name, n, owner)
		if after := ledger(); after != before {
			t.Fatalf("transfer %d wrote sales or stock records: %s -> %s", n, before, after)
		}
		return err
	}
	sales := 0
	sell := func(n int) error {
		sales++
		_, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: ws, OrderDate: f.day, CreatedBy: owner, Status: domain.OrderStatusOpen,
			WalkIn: true, ClientToken: fmt.Sprintf("transfer-544-%d", sales), Items: []domain.OrderItem{{ProductID: id, Quantity: n}}},
			[]domain.InvoicePayment{{Amount: float64(n) * 10, Method: domain.PayCash}}, owner.ID, f.day)
		return err
	}
	revenue := func() int {
		t.Helper()
		var units int
		if err := f.pool.QueryRow(ctx, `SELECT coalesce(sum(i.quantity),0) FROM order_items i JOIN orders o ON o.id=i.order_id
			WHERE o.workspace_id=$1`, ws).Scan(&units); err != nil {
			t.Fatal(err)
		}
		return units
	}

	// 1. Ten units at A; dispatch 4 from A to B.
	if err := move(0, 0, "Store A", 10); err != nil {
		t.Fatal(err)
	}
	expect("stocked at A", map[string]int{"Main": 0, "Store A": 10})
	loc := map[string]int64{}
	rows, err := f.pool.Query(ctx, `SELECT name, id FROM stock_locations WHERE workspace_id=$1`, ws)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		var i int64
		if err := rows.Scan(&n, &i); err != nil {
			t.Fatal(err)
		}
		loc[n] = i
	}
	rows.Close()
	a := loc["Store A"]
	dispatched, err := products.Get(ctx, ws, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := move(a, 0, "Store B", 4); err != nil {
		t.Fatal(err)
	}
	var b int64
	if err := f.pool.QueryRow(ctx, `SELECT id FROM stock_locations WHERE workspace_id=$1 AND name='Store B'`, ws).Scan(&b); err != nil {
		t.Fatal(err)
	}
	// Transfers are instant: the 4 are at B at once, not in transit.
	expect("dispatched", map[string]int{"Main": 0, "Store A": 6, "Store B": 4})

	// 5a. Replaying the same submission (same version) moves nothing more.
	err = TransferStock(ctx, f.pool, ws, id, Transfer{From: a, To: b, Quantity: 4, Version: dispatched.UpdatedAt}, owner)
	if !errors.Is(err, ErrEditConflict) {
		t.Fatalf("replayed transfer: %v", err)
	}
	expect("replayed", map[string]int{"Main": 0, "Store A": 6, "Store B": 4})

	// 2. Only 3 arrived at B. The app has no receipt step for a transfer, so
	// the missing unit is moved off B and written off with a reason.
	if err := move(b, 0, "", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := products.AdjustStock(ctx, ws, id, -1, nil, domain.StockDamaged, "1 short on transfer A to B", owner); err != nil {
		t.Fatal(err)
	}
	expect("shortage written off", map[string]int{"Main": 0, "Store A": 6, "Store B": 3})

	// 3. Nothing beyond what is on hand can be sold, and a refused sale
	// writes nothing.
	before := ledger()
	var short *ErrInsufficientStock
	if err := sell(10); !errors.As(err, &short) || short.Available != 9 {
		t.Fatalf("oversell: %v", err)
	}
	if after := ledger(); after != before {
		t.Fatalf("refused sale wrote records: %s -> %s", before, after)
	}
	if err := sell(2); err != nil {
		t.Fatal(err)
	}
	expect("sold 2 at A", map[string]int{"Main": 0, "Store A": 4, "Store B": 3})

	// 4. Only the sale is revenue: transfers added no order lines.
	if units := revenue(); units != 2 {
		t.Fatalf("sold units %d, want 2", units)
	}

	// 5b. A dispatch from A raced with a sale that needs more than A holds.
	// Whichever wins, A never goes negative and the totals reconcile.
	for round := range 5 {
		start := balances()
		for _, bin := range []struct {
			name string
			id   int64
			want int
		}{{"Store A", a, 4}, {"Store B", b, 3}} {
			if n := bin.want - start[bin.name]; n > 0 {
				if _, err := products.AdjustStock(ctx, ws, id, n, nil, domain.StockCorrection, "restock for race", owner); err != nil {
					t.Fatal(err)
				}
				if err := move(0, bin.id, "", n); err != nil {
					t.Fatal(err)
				}
			}
		}
		start = balances()
		p, err := products.Get(ctx, ws, id)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var moveErr, saleErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			moveErr = TransferStock(ctx, f.pool, ws, id, Transfer{From: a, To: b, Quantity: 3, Version: p.UpdatedAt}, owner)
		}()
		go func() {
			defer wg.Done()
			saleErr = sell(5)
		}()
		wg.Wait()
		if saleErr != nil {
			t.Fatalf("round %d: sale: %v", round, saleErr)
		}
		if moveErr != nil && !errors.Is(moveErr, ErrEditConflict) && !errors.Is(moveErr, ErrTransfer) {
			t.Fatalf("round %d: transfer: %v", round, moveErr)
		}
		got := balances() // also checks nothing is negative and the sum is the total
		total := start["Main"] + start["Store A"] + start["Store B"]
		if got["Main"]+got["Store A"]+got["Store B"] != total-5 {
			t.Fatalf("round %d: %v -> %v after selling 5", round, start, got)
		}
	}

	// 6. The other business never shows here, cannot be reached from here,
	// and is unchanged.
	if got := balances(); len(got) != 3 || got["Their shop"] != 0 {
		t.Fatalf("other tenant's location listed: %v", got)
	}
	if err := move(a, theirShop, "", 1); !errors.Is(err, ErrTransfer) {
		t.Fatalf("into another tenant's location: %v", err)
	}
	if err := move(theirShop, a, "", 1); !errors.Is(err, ErrTransfer) {
		t.Fatalf("out of another tenant's location: %v", err)
	}
	if err := TransferStock(ctx, f.pool, ws, theirs.ID, Transfer{From: theirShop, To: 0, Quantity: 1, Version: theirs.UpdatedAt}, owner); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other tenant's product: %v", err)
	}
	theirNow, err := products.Get(ctx, f.other.ID, theirs.ID)
	if err != nil {
		t.Fatal(err)
	}
	theirBins, err := LocationBalances(ctx, f.pool, theirNow)
	if err != nil {
		t.Fatal(err)
	}
	for _, bin := range theirBins {
		if bin.Name != "Main" && bin.Name != "Their shop" {
			t.Fatalf("this business's location shows for the other tenant: %+v", theirBins)
		}
	}
	if after := otherState(); after != otherBefore {
		t.Fatalf("other tenant changed: %s -> %s", otherBefore, after)
	}

	// The stock records still tell one story.
	if found, err := InventoryDiscrepancies(ctx, f.pool, ws); err != nil || len(found) != 0 {
		t.Fatalf("inventory discrepancies: %+v %v", found, err)
	}
}
