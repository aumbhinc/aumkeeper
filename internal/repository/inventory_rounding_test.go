package repository

// #578: the moving-average cost is kept to 4 decimals and only the cost of
// goods posted for a sale line is rounded to cents, valued so that a
// product's lines add up to the value of its stock. Before, the average was
// kept to the cent: 10 beans at $3.00 and 5 at $4.00 averaged to $3.33, each
// sale took $3.33, and after all 15 were sold $0.05 stayed in inventory.
// Skipped without TEST_DATABASE_URL.

import (
	"context"
	"testing"

	"aumkeeper/internal/domain"
)

// buyBilled orders, receives and bills units of p at cents each: the bill
// debits inventory with exactly units × cents.
func (f poFixture) buyBilled(t *testing.T, p domain.Product, label string, units int, cents int64) {
	t.Helper()
	po := f.order(t, p, units, cents)
	if _, err := f.receive(po, units, poKey(label+"-recv"), f.actor); err != nil {
		t.Fatalf("receive %s: %v", label, err)
	}
	if _, err := RecordSupplierBill(context.Background(), f.pool, f.ws.ID, po.ID, POBillInput{
		Cents: int64(units) * cents, InvoiceRef: "INV-" + label, Key: poKey(label + "-bill"),
	}, f.actor); err != nil {
		t.Fatalf("bill %s: %v", label, err)
	}
}

// costAndStock reads a product's stored cost, as text, and its stock.
func (f poFixture) costAndStock(t *testing.T, p domain.Product) (string, int) {
	t.Helper()
	var cost string
	var stock int
	if err := f.pool.QueryRow(context.Background(), `SELECT cost::text, stock_quantity FROM products WHERE id = $1`, p.ID).Scan(&cost, &stock); err != nil {
		t.Fatal(err)
	}
	return cost, stock
}

// The defect report's repro: receive 10 at $3.00 and 5 at $4.00 on purchase
// orders, bill $50.00, sell all 15 one at a time. Every line records the
// $3.3333 average; the lines' cost of goods (333 or 334 cents each) add up
// to $50.00, and the inventory account ends at exactly $0.00.
func TestAveragedCostClearsInventoryAtZero(t *testing.T) {
	f := newPOFixture(t, "m07-zero")
	ctx := context.Background()
	ws := f.ws
	if err := f.orders.SetTaxRate(ctx, ws.ID, f.actor.ID, 0); err != nil {
		t.Fatal(err)
	}
	inv0, cogs0 := f.ledgerNet(t, ws.ID, "1160"), f.ledgerNet(t, ws.ID, "5100")

	beans := f.poProduct(t, "BEAN", 0, 0, 0) // nothing on hand, no cost yet; sells at $5.00
	f.buyBilled(t, beans, "m07-po1", 10, 300)
	f.buyBilled(t, beans, "m07-po2", 5, 400)
	if cost, stock := f.costAndStock(t, beans); cost != "3.3333" || stock != 15 {
		t.Fatalf("after receiving: cost %s stock %d, want 3.3333 and 15", cost, stock)
	}
	if inv := f.ledgerNet(t, ws.ID, "1160") - inv0; inv != 5000 {
		t.Fatalf("inventory after the bills %d cents, want 5000", inv)
	}

	for i := 0; i < 15; i++ {
		f.sellOn(t, ws, "m07-bean-"+string(rune('a'+i)), []domain.OrderItem{{ProductID: beans.ID, Quantity: 1}}, 5)
	}
	if cost, stock := f.costAndStock(t, beans); cost != "3.3333" || stock != 0 {
		t.Fatalf("after selling: cost %s stock %d, want 3.3333 and 0", cost, stock)
	}
	if n := f.count(t, `SELECT count(*) FROM order_items WHERE product_id = $1 AND unit_cost_snapshot = 3.3333 AND cogs_cents IN (333, 334)`, beans.ID); n != 15 {
		t.Fatalf("%d of 15 lines recorded $3.3333 and 333 or 334 cents", n)
	}
	if n := f.count(t, `SELECT COALESCE(SUM(cogs_cents), 0)::int FROM order_items WHERE product_id = $1`, beans.ID); n != 5000 {
		t.Fatalf("lines' cost of goods add up to %d cents, want 5000", n)
	}
	if cogs := f.ledgerNet(t, ws.ID, "5100") - cogs0; cogs != 5000 {
		t.Errorf("cost of goods sold %d cents, want 5000", cogs)
	}
	if inv := f.ledgerNet(t, ws.ID, "1160") - inv0; inv != 0 {
		t.Errorf("inventory holds %d cents with nothing on the shelf, want exactly 0", inv)
	}
	f.checkBooksBalance(t, ws, "after selling every bean")

	// The dashboard's gross profit uses the same cents as the books.
	snap, err := readProfit(ctx, f.pool, ws.ID, novDay(1), novDay(30))
	if err != nil {
		t.Fatal(err)
	}
	if gp, ok := snap.GrossProfit(); !ok || gp != 7500-5000 {
		t.Errorf("dashboard gross profit %d (known %v), want %d", gp, ok, 7500-5000)
	}

	// So do the products report and the product page, which read the
	// lines' shares (#1653) and were added after #578 was written.
	report, err := NewReportRepository(f.repos).ProductReport(ctx, ws.ID, novDay(1), novDay(30), "")
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, row := range report.Rows {
		if row.ProductID == beans.ID {
			found = true
			if !row.CostKnown || row.CostCents != 5000 {
				t.Errorf("products report: cost %d (known %v), want 5000", row.CostCents, row.CostKnown)
			}
		}
	}
	if !found {
		t.Error("products report has no row for the beans")
	}
	sales, err := NewProductRepository(f.repos).Sales(ctx, ws.ID, beans.ID, novDay(1))
	if err != nil {
		t.Fatal(err)
	}
	if sales.CostCents != 5000 || sales.MissingCost != 0 {
		t.Errorf("product page: cost %d with %d missing, want 5000 and none", sales.CostCents, sales.MissingCost)
	}
}

// Partial returns of a line give back exactly the line's cost between
// them, so restocking everything puts inventory back to the bill; then one
// order with two lines of the same product sells the 15 again and the
// inventory account clears to exactly $0.00.
func TestAveragedCostReturnsAndMultiLineSaleClearInventory(t *testing.T) {
	f := newPOFixture(t, "m07-returns")
	ctx := context.Background()
	ws := f.ws
	if err := f.orders.SetTaxRate(ctx, ws.ID, f.actor.ID, 0); err != nil {
		t.Fatal(err)
	}
	inv0, cogs0 := f.ledgerNet(t, ws.ID, "1160"), f.ledgerNet(t, ws.ID, "5100")
	tea := f.poProduct(t, "TEA", 0, 0, 0)
	f.buyBilled(t, tea, "m07-po3", 10, 300)
	f.buyBilled(t, tea, "m07-po4", 5, 400)

	// Four in one line: the 15 were worth $50.00 and the 11 left are worth
	// round(11 × $3.3333) = $36.67, so the line costs $13.33.
	sale := f.sellOn(t, ws, "m07-tea-four", []domain.OrderItem{{ProductID: tea.ID, Quantity: 4}}, 20)
	if n := f.count(t, `SELECT count(*) FROM order_items WHERE order_id = $1 AND unit_cost_snapshot = 3.3333 AND cogs_cents = 1333`, sale.ID); n != 1 {
		t.Fatalf("the four-unit line did not record $3.3333 and 1333 cents")
	}
	got, err := f.orders.Get(ctx, ws.ID, sale.ID)
	if err != nil || len(got.Items) != 1 {
		t.Fatalf("read sale: %v", err)
	}
	// Return the four one at a time to the shelf: 333 + 333 + 333 + 334.
	for i, want := range []int{333, 333, 333, 334} {
		done, _ := f.reverse(t, ws, sale.ID, "m07-tea-back-"+string(rune('a'+i)), domain.SaleRefund, 20,
			map[int]domain.ReturnItem{got.Items[0].ID: {Quantity: 1, Restock: true}})
		if n := f.count(t, `SELECT COALESCE(SUM(cost_cents), 0)::int FROM sale_reversal_items WHERE reversal_id = $1`, done.ID); n != want {
			t.Errorf("return %d gave back %d cents, want %d", i+1, n, want)
		}
	}
	if _, stock := f.costAndStock(t, tea); stock != 15 {
		t.Fatalf("after the returns: stock %d, want 15", stock)
	}
	if inv, cogs := f.ledgerNet(t, ws.ID, "1160")-inv0, f.ledgerNet(t, ws.ID, "5100")-cogs0; inv != 5000 || cogs != 0 {
		t.Fatalf("after the returns: inventory %d and cost of goods %d cents, want 5000 and 0", inv, cogs)
	}

	// One order, two lines of the same tea (7 then 8): $50.00 - $26.67 and
	// $26.67 - $0.00.
	last := f.sellOn(t, ws, "m07-tea-all", []domain.OrderItem{{ProductID: tea.ID, Quantity: 7}, {ProductID: tea.ID, Quantity: 8}}, 75)
	if n := f.count(t, `SELECT count(*) FROM order_items WHERE order_id = $1 AND ((quantity = 7 AND cogs_cents = 2333) OR (quantity = 8 AND cogs_cents = 2667))`, last.ID); n != 2 {
		t.Fatalf("%d of the two lines carry 2333 and 2667 cents", n)
	}
	if _, stock := f.costAndStock(t, tea); stock != 0 {
		t.Fatalf("after selling everything: stock %d, want 0", stock)
	}
	if inv := f.ledgerNet(t, ws.ID, "1160") - inv0; inv != 0 {
		t.Errorf("inventory holds %d cents with nothing on the shelf, want exactly 0", inv)
	}
	if cogs := f.ledgerNet(t, ws.ID, "5100") - cogs0; cogs != 5000 {
		t.Errorf("cost of goods sold %d cents, want 5000", cogs)
	}
	f.checkBooksBalance(t, ws, "after the returns and the last sale")
}
