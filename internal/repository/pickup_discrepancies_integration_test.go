package repository

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The pickup order check (#527, criterion 4) lists orders whose stock, money
// and stage records disagree, and nothing else. It only reads: the test
// confirms it changes no order, stock, invoice or journal row, and that one
// business never sees another's orders.
func TestPickupDiscrepancies(t *testing.T) {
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

	type shop struct {
		ws      domain.Workspace
		slug    string
		product int
		tokens  int
	}
	newShop := func(name string) *shop {
		t.Helper()
		s := &shop{ws: newWorkspace(t, ctx, pool, name+"-"+suffix+"@example.test"), slug: name + "-" + suffix}
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, s.ws.ID); err != nil {
			t.Fatal(err)
		}
		if err := SaveStorefront(ctx, pool, s.ws.ID, Storefront{WorkspaceID: s.ws.ID, Slug: s.slug, DisplayName: name, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
			VALUES ($1, 'RYE', 'Rye loaf', 5, 50, 'active', true, true, 5) RETURNING id`, s.ws.ID).Scan(&s.product); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason) VALUES ($1, $2, 50, 50, 'opening')`, s.ws.ID, s.product); err != nil {
			t.Fatal(err)
		}
		return s
	}
	order := func(s *shop) int {
		t.Helper()
		s.tokens++
		g := GuestPickup{
			WorkspaceID: s.ws.ID, Slug: s.slug, Name: "Guest", Email: "g-" + suffix + "@example.test", Phone: "555-0100",
			Token: fmt.Sprintf("discrepancy-checkout-token-%s-%d-%03d", suffix, s.ws.ID, s.tokens),
			Items: []domain.OrderItem{{ProductID: s.product, Quantity: 1}}, UnitPrices: []int64{500}, ExpectedCents: 500,
		}
		o, err := CreateGuestPickup(ctx, pool, g)
		if err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}

	a, b := newShop("disc-a"), newShop("disc-b")
	healthy := order(a)
	notTaken := order(a)
	exec(`DELETE FROM stock_movements WHERE order_id = $1 AND reason = 'sale'`, notTaken)

	cancel := func(id int) {
		exec(`UPDATE orders SET status = 'cancelled' WHERE id = $1`, id)
		exec(`UPDATE pickup_workflows SET stage = 'declined' WHERE order_id = $1`, id)
	}
	giveBack := func(id int) {
		exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, order_id) VALUES ($1, $2, 1, 50, 'cancelled', $3)`, a.ws.ID, a.product, id)
	}
	cancelledOK := order(a)
	cancel(cancelledOK)
	giveBack(cancelledOK)
	notReturned := order(a)
	cancel(notReturned)
	twice := order(a)
	cancel(twice)
	giveBack(twice)
	giveBack(twice)

	paidCancelled := order(a)
	cancel(paidCancelled)
	giveBack(paidCancelled)
	var paidInvoice int
	if err := pool.QueryRow(ctx, `INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, amount_paid, status, paid_on)
		VALUES ($1, 900, $2, CURRENT_DATE, CURRENT_DATE, 5, 5, 'paid', CURRENT_DATE) RETURNING id`, a.ws.ID, paidCancelled).Scan(&paidInvoice); err != nil {
		t.Fatal(err)
	}

	handedOverNoRecord := order(a)
	exec(`UPDATE orders SET status = 'fulfilled' WHERE id = $1`, handedOverNoRecord)
	exec(`UPDATE pickup_workflows SET stage = 'collected' WHERE order_id = $1`, handedOverNoRecord)

	handedOverUnpaidRecorded := order(a)
	exec(`UPDATE orders SET status = 'fulfilled' WHERE id = $1`, handedOverUnpaidRecorded)
	exec(`UPDATE pickup_workflows SET stage = 'collected', unpaid_handoff_cents = 500, unpaid_reason = 'Pays Friday' WHERE order_id = $1`, handedOverUnpaidRecorded)

	owes := order(a)
	exec(`UPDATE orders SET status = 'fulfilled' WHERE id = $1`, owes)
	exec(`UPDATE pickup_workflows SET stage = 'collected' WHERE order_id = $1`, owes)
	if err := pool.QueryRow(ctx, `INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, amount_paid, status)
		VALUES ($1, 901, $2, CURRENT_DATE, CURRENT_DATE, 5, 0, 'unpaid') RETURNING id`, a.ws.ID, owes).Scan(new(int)); err != nil {
		t.Fatal(err)
	}

	mismatch := order(a)
	exec(`UPDATE orders SET status = 'fulfilled' WHERE id = $1`, mismatch) // stage stays "new"

	// The other business has its own problem, which A must never see.
	bad := order(b)
	exec(`DELETE FROM stock_movements WHERE order_id = $1 AND reason = 'sale'`, bad)

	snapshot := func() string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, `SELECT
			(SELECT COUNT(*) || '/' || COALESCE(SUM(total), 0) FROM orders) || '|' ||
			(SELECT COUNT(*) || '/' || COALESCE(SUM(change), 0) FROM stock_movements) || '|' ||
			(SELECT COUNT(*) || '/' || COALESCE(SUM(amount_paid), 0) FROM invoices) || '|' ||
			(SELECT COUNT(*) FROM pickup_events)`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := snapshot()
	repo := NewPickupWorkflowRepository(New(pool))
	found, truncated, err := repo.PickupDiscrepancies(ctx, a.ws.ID, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Fatal("not expected to be truncated")
	}
	if after := snapshot(); after != before {
		t.Errorf("the check changed data: %s -> %s", before, after)
	}

	want := map[int]map[string]bool{
		notTaken:           {DiscrepancyStockNotTaken: true},
		notReturned:        {DiscrepancyStockNotReturned: true},
		twice:              {DiscrepancyStockReturnedTwice: true},
		paidCancelled:      {DiscrepancyPaidButCancelled: true},
		handedOverNoRecord: {DiscrepancyNoPaymentRecord: true},
		owes:               {DiscrepancyBalanceAfterHandoff: true},
		// Handed over unpaid before such orders were invoiced (#1108).
		handedOverUnpaidRecorded: {DiscrepancyUnpaidNotInvoiced: true},
		mismatch:                 {DiscrepancyStageMismatch: true, DiscrepancyNoPaymentRecord: true},
	}
	got := map[int]map[string]bool{}
	for _, d := range found {
		if got[d.OrderID] == nil {
			got[d.OrderID] = map[string]bool{}
		}
		got[d.OrderID][d.Kind] = true
		if d.OrderID == bad {
			t.Errorf("business A was shown business B's order %d", bad)
		}
		if d.Kind == DiscrepancyPaidButCancelled && d.InvoiceID != paidInvoice {
			t.Errorf("paid-but-cancelled finding names invoice %d, want %d", d.InvoiceID, paidInvoice)
		}
	}
	for id, kinds := range want {
		for kind := range kinds {
			if !got[id][kind] {
				t.Errorf("order %d: missing finding %q (got %v)", id, kind, got[id])
			}
		}
		if len(got[id]) != len(kinds) {
			t.Errorf("order %d: findings %v, want exactly %v", id, got[id], kinds)
		}
	}
	for _, id := range []int{healthy, cancelledOK} {
		if len(got[id]) != 0 {
			t.Errorf("order %d is consistent but was flagged: %v", id, got[id])
		}
	}

	// B sees only its own, and a small limit reports truncation.
	foundB, _, err := repo.PickupDiscrepancies(ctx, b.ws.ID, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(foundB) != 1 || foundB[0].OrderID != bad || foundB[0].Kind != DiscrepancyStockNotTaken {
		t.Errorf("business B findings = %+v, want one stock_not_taken for order %d", foundB, bad)
	}
	few, truncated, err := repo.PickupDiscrepancies(ctx, a.ws.ID, time.Now(), 2)
	if err != nil || len(few) != 2 || !truncated {
		t.Errorf("limit 2: got %d findings, truncated=%v, err=%v", len(few), truncated, err)
	}
}
