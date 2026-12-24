package repository

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// A delivery locks its products by ID, whatever the order of its lines, as
// an import's batch does, so the two can't deadlock (#1415).
func TestDeliveryLocksProductsInOrder(t *testing.T) {
	f := newPOFixture(t, "lock-1415")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ws := f.ws.ID
	const products, deliveries = 40, 25
	var ids []int
	var lines []POLineInput
	for n := range products {
		p := f.poProduct(t, fmt.Sprintf("RL-%02d", n), 10, 0, 2)
		ids = append(ids, p.ID)
		lines = append(lines, POLineInput{ProductID: p.ID, Units: 1000, UnitCostCents: 200})
	}
	po, err := CreatePurchaseOrder(ctx, f.pool, ws, PurchaseOrderInput{SupplierID: f.supplier.ID, Key: poKey("rl-order"), Lines: lines}, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	if po, err = ApprovePurchaseOrder(ctx, f.pool, ws, po.ID, f.actor); err != nil {
		t.Fatal(err)
	}
	var arrived []POReceiveLine
	for _, l := range po.Lines {
		arrived = append(arrived, POReceiveLine{LineID: l.ID, Units: 1})
	}
	slices.SortFunc(arrived, func(a, b POReceiveLine) int { return int(b.LineID - a.LineID) }) // last product first
	receive := func(key string) error {
		_, err := ReceivePurchaseOrder(ctx, f.pool, ws, po.ID, POReceiveInput{Lines: arrived, Key: poKey(key)}, f.actor)
		return err
	}

	// While someone holds the first product, the delivery waits and holds
	// none of the others.
	first, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(context.Background())
	var pid int
	if err := first.QueryRow(ctx, `SELECT pg_backend_pid() FROM products WHERE id = $1 FOR UPDATE`, ids[0]).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- receive("rl-waits") }()
	for waiting := false; !waiting; time.Sleep(5 * time.Millisecond) {
		if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := first.Exec(ctx, `SELECT 1 FROM products WHERE id = $1 FOR UPDATE NOWAIT`, ids[products-1]); err != nil {
		t.Errorf("the delivery holds its last product while it waits for its first: %v", err)
	}
	first.Rollback(ctx)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// And beside real batches of an import that changes the same products.
	repo := NewProductImportRepository(f.repos)
	id, err := repo.Add(ctx, domain.ProductImport{WorkspaceID: ws, FileName: "prices.csv", File: []byte{1}})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Start(ctx, ws, id, 1, nil); err != nil {
		t.Fatal(err)
	}
	i, err := repo.Claim(ctx, strings.Repeat("t", 20))
	if err != nil || i.ID != id {
		t.Fatalf("claimed %d: %v", i.ID, err)
	}
	batches := make(chan error, 1)
	stop := make(chan struct{})
	ran := 0
	go func() {
		for ; ; ran++ {
			select {
			case <-stop:
				batches <- nil
				return
			default:
			}
			var rows []domain.ProductImportRow
			changes := map[int]domain.ImportChange{}
			for n, p := range ids {
				position := ran*products + n
				rows = append(rows, domain.ProductImportRow{Position: position, Line: position + 2})
				price := int64(500 + ran%2)
				changes[position] = domain.ImportChange{ProductID: p, Price: &[2]int64{price, 1001 - price}}
			}
			if err := repo.ApplyChanges(ctx, i, rows, changes); err != nil {
				batches <- err
				return
			}
		}
	}()
	failed := 0
	for n := range deliveries {
		if err := receive(fmt.Sprintf("rl-delivery-%d", n)); err != nil {
			failed++
			t.Logf("delivery %d: %v", n, err)
		}
	}
	close(stop)
	if err := <-batches; err != nil {
		t.Errorf("a batch: %v", err)
	}
	if failed > 0 || ran < 5 {
		t.Errorf("%d of %d deliveries failed beside %d batches", failed, deliveries, ran)
	}
	want := products * (10 + 1 + deliveries)
	if got := f.count(t, `SELECT sum(stock_quantity)::int FROM products WHERE workspace_id = $1 AND sku LIKE 'RL-%'`, ws); got != want {
		t.Errorf("%d units on hand, want %d", got, want)
	}
}
