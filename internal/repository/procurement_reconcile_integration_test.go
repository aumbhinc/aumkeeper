package repository

// #538, the slice main can run today (there are no purchase orders or
// suppliers yet, #457): one product is received at two costs, a delivery
// form is submitted twice, then it is sold at the counter and by pickup,
// one pickup is declined and one counter line is returned. Stock on hand,
// stock movements, receipts, recorded cost, ledger postings and the reorder
// list must all tell the same story.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

func TestReceivingSaleAndReturnReconcileStockCostAndLedger(t *testing.T) {
	f := newPOSFixture(t, "procure")
	ctx := context.Background()
	ws := f.ws
	if err := setTestRate(ctx, f.orders, ws.ID, 5); err != nil {
		t.Fatal(err)
	}
	slug := fmt.Sprintf("procure-%d", time.Now().UnixNano())
	if err := SaveStorefront(ctx, f.pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: "Procure", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	// A product with nothing on hand, no cost yet, and a reorder level of 4.
	p, err := NewProductRepository(f.repos).Create(ctx, domain.Product{
		WorkspaceID: ws.ID, SKU: "WIDGET", Name: "Widget", Unit: "each", Price: 5, StockQuantity: 0,
		ReorderLevel: 4, Status: domain.ProductStatusActive,
	}, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE products SET online_published = true, online_pickup = true, online_price = 5 WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}

	stock := func() int {
		t.Helper()
		return f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, p.ID)
	}
	cost := func() float64 {
		t.Helper()
		var c float64
		if err := f.pool.QueryRow(ctx, `SELECT cost::float8 FROM products WHERE id = $1`, p.ID).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	// agree checks that stock equals its movements, every movement's
	// running balance matches, and each receipt is one received movement.
	agree := func(when string) {
		t.Helper()
		if n := f.count(t, `SELECT count(*) FROM products p WHERE p.id = $1 AND p.stock_quantity <> COALESCE((SELECT SUM(change) FROM stock_movements m WHERE m.product_id = p.id), 0)`, p.ID); n != 0 {
			t.Fatalf("%s: stock does not equal the sum of its movements", when)
		}
		if n := f.count(t, `
			SELECT count(*) FROM (SELECT balance, SUM(change) OVER (ORDER BY id) AS running FROM stock_movements WHERE product_id = $1) x
			WHERE balance <> running`, p.ID); n != 0 {
			t.Fatalf("%s: %d movements carry a balance that is not the running total", when, n)
		}
		if n := f.count(t, `SELECT count(*) FROM stock_receipts r LEFT JOIN stock_movements m ON m.id = r.movement_id AND m.change = r.units WHERE r.product_id = $1 AND m.id IS NULL`, p.ID); n != 0 {
			t.Fatalf("%s: %d receipts do not match their movement", when, n)
		}
		f.checkBooksBalance(t, ws, when)
	}
	receive := func(key string, packs int, cents int64) Receipt {
		t.Helper()
		r, err := ReceiveStock(ctx, f.pool, ws.ID, p.ID, ReceiptInput{Packs: packs, PackCostCents: &cents, Key: key}, f.actor)
		if err != nil {
			t.Fatalf("receive %s: %v", key, err)
		}
		return r
	}

	// Receive 6 at $2.00, then 4 at $3.00: cost averages to $2.40.
	r1 := receive("receipt-first-delivery-6", 6, 200)
	if stock() != 6 || cost() != 2 || r1.Duplicate {
		t.Fatalf("after first delivery: stock %d cost %.2f dup %v", stock(), cost(), r1.Duplicate)
	}
	r2 := receive("receipt-second-delivery-4", 4, 300)
	if stock() != 10 || cost() != 2.4 || r2.CostBefore != 2 || r2.CostAfter != 2.4 || r2.StockBefore != 6 || r2.StockAfter != 10 {
		t.Fatalf("after second delivery: stock %d cost %.2f receipt %+v", stock(), cost(), r2)
	}
	// The form is submitted twice: nothing more is received.
	again := receive("receipt-second-delivery-4", 4, 300)
	if !again.Duplicate || again.ID != r2.ID || stock() != 10 || cost() != 2.4 {
		t.Fatalf("double submit: dup %v id %d/%d stock %d cost %.2f", again.Duplicate, again.ID, r2.ID, stock(), cost())
	}
	if n := f.count(t, `SELECT count(*) FROM stock_receipts WHERE product_id = $1`, p.ID); n != 2 {
		t.Fatalf("%d receipts, want 2", n)
	}
	if n := f.count(t, `SELECT count(*) FROM stock_movements WHERE product_id = $1 AND reason = 'received'`, p.ID); n != 2 {
		t.Fatalf("%d received movements, want 2", n)
	}
	agree("after receiving")
	if list := f.lowStock(t, ws.ID); len(list) != 0 {
		t.Fatalf("10 on hand with a level of 4 should not be on the reorder list: %v", list)
	}

	// A counter sale of 3 and a pickup order of 2.
	sale := f.sellOn(t, ws, "proc-s1", []domain.OrderItem{{ProductID: p.ID, Quantity: 3}}, 15.75)
	if stock() != 7 {
		t.Fatalf("after counter sale: stock %d, want 7", stock())
	}
	pickup, err := CreateGuestPickup(ctx, f.pool, GuestPickup{WorkspaceID: ws.ID, Slug: slug, Name: "Guest", Email: "g-" + slug + "@example.test", Phone: "555-0100",
		Token: "procure-checkout-token-" + slug, Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 2}}, UnitPrices: []int64{500}, ExpectedCents: 1050, ExpectedTax: 50})
	if err != nil {
		t.Fatal(err)
	}
	if stock() != 5 {
		t.Fatalf("after pickup order: stock %d, want 5", stock())
	}
	// Both orders recorded the averaged cost, not the first delivery's.
	if n := f.count(t, `SELECT count(*) FROM order_items WHERE product_id = $1 AND unit_cost_snapshot = 2.40`, p.ID); n != 2 {
		t.Fatalf("%d order lines recorded $2.40, want 2", n)
	}
	agree("after sale and pickup")

	// The pickup is declined (stock returns once); one unit of the counter
	// sale is returned to stock.
	pickups := NewPickupWorkflowRepository(f.repos)
	if _, err := pickups.Transition(ctx, ws.ID, pickup.ID, PickupAction{Action: "decline", Version: 0, EventKey: "procure-decline-" + slug, Reason: "Sold out"}); err != nil {
		t.Fatal(err)
	}
	if stock() != 7 {
		t.Fatalf("after decline: stock %d, want 7", stock())
	}
	got, err := f.orders.Get(ctx, ws.ID, sale.ID)
	if err != nil || len(got.Items) != 1 {
		t.Fatalf("read sale: %v", err)
	}
	f.reverse(t, ws, sale.ID, "proc-r1", domain.SaleRefund, 20, map[int]domain.ReturnItem{got.Items[0].ID: {Quantity: 1, Restock: true}})
	if stock() != 8 {
		t.Fatalf("after return: stock %d, want 8", stock())
	}
	agree("after decline and return")
	if list := f.lowStock(t, ws.ID); len(list) != 0 {
		t.Fatalf("8 on hand should not be on the reorder list: %v", list)
	}

	// Selling 5 more takes it to 3, under the level of 4: now it is listed.
	f.sellOn(t, ws, "proc-s2", []domain.OrderItem{{ProductID: p.ID, Quantity: 5}}, 26.25)
	if stock() != 3 {
		t.Fatalf("final stock %d, want 3", stock())
	}
	agree("after the last sale")
	if list := f.lowStock(t, ws.ID); len(list) != 1 || list[0] != fmt.Sprintf("WIDGET:%d", 3) {
		t.Fatalf("reorder list = %v, want [WIDGET:3]", list)
	}
	if cost() != 2.4 {
		t.Fatalf("selling changed the cost: %.2f", cost())
	}

	// Ledger: 7 units net were sold (3 - 1 + 5) at $2.40, and the pickup that
	// was declined posted nothing. Cost of goods sold and the inventory credit
	// both equal that, and the movements say the same 7 units left stock.
	const wantCents = 7 * 240
	cogs, inv := f.ledgerNet(t, ws.ID, "5100"), f.ledgerNet(t, ws.ID, "1160")
	if cogs != wantCents || inv != -wantCents {
		t.Errorf("cost of goods sold %d and inventory %d, want %d and %d", cogs, inv, wantCents, -wantCents)
	}
	if n := f.count(t, `SELECT -COALESCE(SUM(change), 0) FROM stock_movements WHERE product_id = $1 AND reason <> 'received'`, p.ID); n != 7 {
		t.Errorf("%d units net left stock, want 7", n)
	}
	if n := f.count(t, `SELECT count(*) FROM accounting_journals WHERE workspace_id = $1 AND posted AND source_key = $2`, ws.ID, fmt.Sprintf("pos-sale:%d", pickup.ID)); n != 0 {
		t.Errorf("the declined pickup posted %d sale journals", n)
	}
	// Known gap, not asserted: receiving posts no journal, so the inventory
	// account is not a valuation of stock on hand (3 × $2.40). Tracked with
	// perpetual inventory (#578).
}

// sellOn makes a counter sale paid in cash and returns it.
func (f posFixture) sellOn(t *testing.T, ws domain.Workspace, token string, items []domain.OrderItem, cash float64) domain.Order {
	t.Helper()
	return f.sell(t, ws, token, 15, 0, items, []domain.InvoicePayment{{Amount: cash, Method: domain.PayCash}})
}

// lowStock is the reorder list as the dashboard builds it.
func (f posFixture) lowStock(t *testing.T, ws int) []string {
	t.Helper()
	day := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	s, err := NewReportRepository(f.repos).Executive(context.Background(), ws, day.AddDate(0, -1, 0), day, day, day.AddDate(0, -1, 0), day)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range s.LowStock {
		out = append(out, fmt.Sprintf("%s:%d", p.SKU, p.StockQuantity))
	}
	return out
}

// ledgerNet is an account's debit minus credit over posted journals.
func (f posFixture) ledgerNet(t *testing.T, ws int, code string) int64 {
	t.Helper()
	var n int64
	if err := f.pool.QueryRow(context.Background(), `
		SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint
		FROM accounting_lines l
		JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id
		JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
		WHERE l.workspace_id = $1 AND a.code = $2 AND j.posted`, ws, code).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
