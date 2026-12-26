package repository

// #538, #457: suppliers, purchase orders and receiving, against a real
// database. Skipped without TEST_DATABASE_URL. The first test is the
// acceptance scenario: start with two units, order ten without raising
// sellable stock, receive six then four, sell nine, three are left and the
// reorder list says so, and the supplier's balance and the recorded costs
// reconcile to the receipts and the books.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

type poFixture struct {
	posFixture
	supplier Supplier
}

func newPOFixture(t *testing.T, tag string) poFixture {
	t.Helper()
	f := newPOSFixture(t, tag)
	s, err := CreateSupplier(context.Background(), f.pool, f.ws.ID,
		SupplierInput{Name: "Acme Wholesale", Terms: "Net 30", LeadTimeDays: 5}, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	return poFixture{posFixture: f, supplier: s}
}

// poKey is a one-time form key: a label and the clock, 16 to 40 characters.
func poKey(label string) string { return fmt.Sprintf("%s-%d", label, time.Now().UnixNano()) }

func (f poFixture) poProduct(t *testing.T, sku string, stock, level int, cost float64) domain.Product {
	t.Helper()
	p, err := NewProductRepository(f.repos).Create(context.Background(), domain.Product{
		WorkspaceID: f.ws.ID, SKU: sku, Name: "Item " + sku, Unit: "each", Price: 5, Cost: cost,
		StockQuantity: stock, ReorderLevel: level, Status: domain.ProductStatusActive,
	}, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// order makes, approves and sends a one-line order for a product.
func (f poFixture) order(t *testing.T, p domain.Product, units int, costCents int64) PurchaseOrder {
	t.Helper()
	ctx := context.Background()
	o, err := CreatePurchaseOrder(ctx, f.pool, f.ws.ID, PurchaseOrderInput{
		SupplierID: f.supplier.ID, Key: poKey("order-" + p.SKU),
		Lines: []POLineInput{{ProductID: p.ID, Units: units, UnitCostCents: costCents}},
	}, f.actor)
	if err != nil {
		t.Fatalf("create order: %v", err)
	}
	if o, err = ApprovePurchaseOrder(ctx, f.pool, f.ws.ID, o.ID, f.actor); err != nil {
		t.Fatalf("approve order: %v", err)
	}
	if o, err = SendPurchaseOrder(ctx, f.pool, f.ws.ID, o.ID, f.actor); err != nil {
		t.Fatalf("send order: %v", err)
	}
	return o
}

func (f poFixture) receive(po PurchaseOrder, units int, key string, by domain.User) (POReceiveResult, error) {
	return ReceivePurchaseOrder(context.Background(), f.pool, f.ws.ID, po.ID, POReceiveInput{
		Lines: []POReceiveLine{{LineID: po.Lines[0].ID, Units: units}}, VendorRef: "slip-1", Key: key,
	}, by)
}

func (f poFixture) member(t *testing.T, email string) domain.User {
	t.Helper()
	ctx := context.Background()
	u, err := NewAccountRepository(f.repos).UpsertUser(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, f.ws.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	return u
}

// agree checks the product's stock equals its movements, every running
// balance matches, each receipt is one received movement, and the order's
// received units equal its receipts.
func (f poFixture) agree(t *testing.T, p domain.Product, po PurchaseOrder, when string) {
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
	if n := f.count(t, `
		SELECT count(*) FROM purchase_order_lines l
		WHERE l.po_id = $1 AND l.received_units <> COALESCE((SELECT SUM(r.units) FROM stock_receipts r WHERE r.po_line_id = l.id), 0)`, po.ID); n != 0 {
		t.Fatalf("%s: %d order lines count units that their receipts do not", when, n)
	}
	f.checkBooksBalance(t, f.ws, when)
}

func TestPurchaseOrderAcceptanceScenario(t *testing.T) {
	f := newPOFixture(t, "ak05")
	ctx := context.Background()
	ws := f.ws
	if err := setTestRate(ctx, f.orders, ws.ID, 5); err != nil {
		t.Fatal(err)
	}
	// Two units on hand at $2.00, reorder level 4.
	p := f.poProduct(t, "WIDGET", 2, 4, 2.00)
	stock := func() int { return f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, p.ID) }
	cost := func() float64 {
		t.Helper()
		var c float64
		if err := f.pool.QueryRow(ctx, `SELECT cost::float8 FROM products WHERE id = $1`, p.ID).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	movements := func() int { return f.count(t, `SELECT count(*) FROM stock_movements WHERE product_id = $1`, p.ID) }
	journals := func() int {
		return f.count(t, `SELECT count(*) FROM accounting_journals WHERE workspace_id = $1`, ws.ID)
	}
	suggestions := func() []ReorderSuggestion {
		t.Helper()
		s, err := ReorderSuggestions(ctx, f.pool, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	// At two units with a level of 4 it is already on the reorder list.
	if s := suggestions(); len(s) != 1 || s[0].ProductID != p.ID || s[0].Stock != 2 || s[0].OnOrder != 0 || s[0].Units != 6 {
		t.Fatalf("reorder suggestions at the start = %+v, want WIDGET with 2 on hand and 6 suggested", s)
	}
	m0, j0 := movements(), journals()
	inv0, cogs0, pay0 := f.ledgerNet(t, ws.ID, "1160"), f.ledgerNet(t, ws.ID, "5100"), f.ledgerNet(t, ws.ID, "2100")

	// Order ten at $3.00. A draft, an approval and a send are a plan: no
	// stock, no movement, no journal.
	po, err := CreatePurchaseOrder(ctx, f.pool, ws.ID, PurchaseOrderInput{
		SupplierID: f.supplier.ID, Key: poKey("ak05-create"),
		Lines: []POLineInput{{ProductID: p.ID, Units: 10, UnitCostCents: 300}},
	}, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	if po.Status != POStatusDraft || po.Label() != "PO-0001" || len(po.Lines) != 1 || po.OrderedCents() != 3000 {
		t.Fatalf("new order = %+v", po)
	}
	if stock() != 2 || movements() != m0 || journals() != j0 {
		t.Fatalf("a draft moved something: stock %d, movements %d/%d, journals %d/%d", stock(), movements(), m0, journals(), j0)
	}
	if s := suggestions(); len(s) != 1 {
		t.Fatalf("a draft is not on order yet, so the product is still suggested: %+v", s)
	}
	if po, err = ApprovePurchaseOrder(ctx, f.pool, ws.ID, po.ID, f.actor); err != nil || po.Status != POStatusApproved {
		t.Fatalf("approve: %+v, %v", po, err)
	}
	if po, err = SendPurchaseOrder(ctx, f.pool, ws.ID, po.ID, f.actor); err != nil || po.Status != POStatusSent {
		t.Fatalf("send: %+v, %v", po, err)
	}
	if again, err := SendPurchaseOrder(ctx, f.pool, ws.ID, po.ID, f.actor); err != nil || again.Status != POStatusSent {
		t.Fatalf("sending twice: %+v, %v", again, err)
	}
	if stock() != 2 || movements() != m0 || journals() != j0 {
		t.Fatalf("ordering raised sellable stock or posted: stock %d, movements %d/%d, journals %d/%d", stock(), movements(), m0, journals(), j0)
	}
	// Ten on order covers the level, so it is not suggested a second time.
	if s := suggestions(); len(s) != 0 {
		t.Fatalf("units already on order were suggested again: %+v", s)
	}
	if n := f.count(t, `SELECT count(*) FROM purchase_orders WHERE workspace_id = $1`, ws.ID); n != 1 {
		t.Fatalf("%d orders after approving and sending, want 1", n)
	}

	// Receive six: 2 on hand at $2.00 and 6 at $3.00 average to $2.75.
	key1 := poKey("ak05-recv-six")
	r1, err := f.receive(po, 6, key1, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	if r1.Duplicate || r1.Order.Status != POStatusPartlyReceived || r1.Order.Lines[0].ReceivedUnits != 6 || r1.Order.Lines[0].Outstanding() != 4 {
		t.Fatalf("after six: %+v", r1.Order)
	}
	if stock() != 8 || cost() != 2.75 || len(r1.Receipts) != 1 || r1.Receipts[0].CostBefore != 2 || r1.Receipts[0].CostAfter != 2.75 {
		t.Fatalf("after six: stock %d cost %.2f receipts %+v", stock(), cost(), r1.Receipts)
	}
	// The same form submitted again receives nothing more.
	dup, err := f.receive(po, 6, key1, f.actor)
	if err != nil || !dup.Duplicate || stock() != 8 || dup.Order.Lines[0].ReceivedUnits != 6 {
		t.Fatalf("double submit: dup %v stock %d order %+v err %v", dup.Duplicate, stock(), dup.Order.Lines, err)
	}
	if n := f.count(t, `SELECT count(*) FROM stock_receipts WHERE product_id = $1 AND po_line_id IS NOT NULL`, p.ID); n != 1 {
		t.Fatalf("%d order receipts after a double submit, want 1", n)
	}
	// Five more than the four still outstanding is refused whole.
	if _, err := f.receive(po, 5, poKey("ak05-recv-over"), f.actor); !errors.Is(err, ErrOverReceipt) {
		t.Fatalf("over-receipt error = %v, want ErrOverReceipt", err)
	}
	if stock() != 8 {
		t.Fatalf("a refused over-receipt changed stock to %d", stock())
	}
	f.agree(t, p, po, "after six")

	// Receive the last four: 8 at $2.75 and 4 at $3.00 average to $2.8333
	// (kept to 4 decimals, #578).
	r2, err := f.receive(po, 4, poKey("ak05-recv-four"), f.actor)
	if err != nil {
		t.Fatal(err)
	}
	if r2.Order.Status != POStatusReceived || r2.Order.OutstandingUnits() != 0 {
		t.Fatalf("after ten: %+v", r2.Order)
	}
	if stock() != 12 || cost() != 2.8333 || r2.Receipts[0].CostBefore != 2.75 || r2.Receipts[0].CostAfter != 2.8333 {
		t.Fatalf("after ten: stock %d cost %.4f receipt %+v", stock(), cost(), r2.Receipts[0])
	}
	f.agree(t, p, po, "after ten")
	if list := f.lowStock(t, ws.ID); len(list) != 0 {
		t.Fatalf("12 on hand is not low stock: %v", list)
	}

	// Sell nine at the counter: three are left, under the level of four.
	f.sellOn(t, ws, "ak05-sale-nine", []domain.OrderItem{{ProductID: p.ID, Quantity: 9}}, 47.25)
	if stock() != 3 {
		t.Fatalf("after selling nine: stock %d, want 3", stock())
	}
	f.agree(t, p, po, "after the sale")
	if list := f.lowStock(t, ws.ID); len(list) != 1 || list[0] != "WIDGET:3" {
		t.Fatalf("low stock = %v, want [WIDGET:3]", list)
	}
	if s := suggestions(); len(s) != 1 || s[0].Stock != 3 || s[0].OnOrder != 0 || s[0].Units != 5 || s[0].UnitCostCents != 283 {
		t.Fatalf("reorder suggestions after the sale = %+v, want WIDGET at 3 with 5 suggested at $2.83", s)
	}
	// The sale recorded the averaged cost, and cost of goods sold says so:
	// the twelve on hand were worth round(12 × $2.8333) = $34.00 and the
	// three left round(3 × $2.8333) = $8.50, so the nine cost $25.50 (not
	// 9 × $2.83 = $25.47).
	if n := f.count(t, `SELECT count(*) FROM order_items WHERE product_id = $1 AND unit_cost_snapshot = 2.8333 AND cogs_cents = 2550`, p.ID); n != 1 {
		t.Fatalf("%d order lines recorded $2.8333 and 2550 cents, want 1", n)
	}
	const soldCents = 2550
	if cogs := f.ledgerNet(t, ws.ID, "5100") - cogs0; cogs != soldCents {
		t.Fatalf("cost of goods sold %d, want %d", cogs, soldCents)
	}

	// The order reconciles: ten ordered and received at $3.00 each.
	rec, err := ReconcilePurchaseOrder(ctx, f.pool, ws.ID, po.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := POReconciliation{OrderedUnits: 10, ReceivedUnits: 10, OrderedCents: 3000, ReceivedCents: 3000, UnbilledCents: 3000}
	if rec != want {
		t.Fatalf("reconciliation = %+v, want %+v", rec, want)
	}
	bal, err := SupplierBalanceFor(ctx, f.pool, ws.ID, f.supplier.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bal != (SupplierBalance{ReceivedCents: 3000, UnbilledReceivedCents: 3000}) {
		t.Fatalf("supplier balance before the bill = %+v", bal)
	}

	// The supplier's bill posts once: debit inventory, credit payables.
	billKey := poKey("ak05-bill")
	j1 := journals()
	bill, err := RecordSupplierBill(ctx, f.pool, ws.ID, po.ID, POBillInput{Cents: 3000, InvoiceRef: "INV-100", Key: billKey}, f.actor)
	if err != nil || bill.Duplicate || bill.Cents != 3000 {
		t.Fatalf("bill: %+v, %v", bill, err)
	}
	if journals() != j1+1 {
		t.Fatalf("a bill posted %d journals, want 1", journals()-j1)
	}
	again, err := RecordSupplierBill(ctx, f.pool, ws.ID, po.ID, POBillInput{Cents: 3000, InvoiceRef: "INV-100", Key: billKey}, f.actor)
	if err != nil || !again.Duplicate || again.ID != bill.ID || journals() != j1+1 {
		t.Fatalf("bill resubmitted: %+v, journals %d, err %v", again, journals()-j1, err)
	}
	// The same supplier invoice under another form key is refused, not posted.
	if _, err := RecordSupplierBill(ctx, f.pool, ws.ID, po.ID, POBillInput{Cents: 3000, InvoiceRef: " inv-100 ", Key: poKey("ak05-bill-again")}, f.actor); !errors.Is(err, ErrSupplierInvoiceUsed) {
		t.Fatalf("same invoice again = %v, want ErrSupplierInvoiceUsed", err)
	}
	if journals() != j1+1 {
		t.Fatalf("a refused invoice posted a journal")
	}
	if pay := f.ledgerNet(t, ws.ID, "2100") - pay0; pay != -3000 {
		t.Fatalf("accounts payable %d, want -3000", pay)
	}
	if inv := f.ledgerNet(t, ws.ID, "1160") - inv0; inv != 3000-soldCents {
		t.Fatalf("inventory %d, want %d (bill less cost of the nine sold)", inv, 3000-soldCents)
	}
	f.checkBooksBalance(t, ws, "after the bill")
	bal, err = SupplierBalanceFor(ctx, f.pool, ws.ID, f.supplier.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bal != (SupplierBalance{ReceivedCents: 3000, BilledCents: 3000, OwedCents: 3000}) {
		t.Fatalf("supplier balance after the bill = %+v", bal)
	}

	// Pay $10.00 of it: $20.00 is still owed, and payables agree.
	if err := accounting.SeedCatalog(ctx, f.pool, int64(ws.ID)); err != nil {
		t.Fatal(err)
	}
	var checking int64
	if err := f.pool.QueryRow(ctx, `SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = '1110'`, ws.ID).Scan(&checking); err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.PayBills(ctx, f.pool, accounting.VendorPayment{
		WorkspaceID: int64(ws.ID), Ref: poKey("ak05-pay"), Date: time.Now().UTC(), PaymentAccountID: checking,
		Bills: []accounting.BillAmount{{BillKey: bill.BillKey, Cents: 1000}},
	}, int64(f.actor.ID)); err != nil {
		t.Fatal(err)
	}
	bal, err = SupplierBalanceFor(ctx, f.pool, ws.ID, f.supplier.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bal != (SupplierBalance{ReceivedCents: 3000, BilledCents: 3000, OwedCents: 2000, SettledCents: 1000}) {
		t.Fatalf("supplier balance after a part payment = %+v", bal)
	}
	if pay := f.ledgerNet(t, ws.ID, "2100") - pay0; pay != -2000 {
		t.Fatalf("accounts payable %d after paying $10.00, want -2000", pay)
	}
	f.checkBooksBalance(t, ws, "after the payment")
}

func TestCancelRemainderKeepsWhatWasReceived(t *testing.T) {
	f := newPOFixture(t, "ak05cancel")
	ctx := context.Background()
	p := f.poProduct(t, "CASE", 0, 0, 0)
	po := f.order(t, p, 100, 1000)

	key := poKey("cancel-recv-sixty")
	if _, err := f.receive(po, 60, key, f.actor); err != nil {
		t.Fatal(err)
	}
	got, err := GetPurchaseOrder(ctx, f.pool, f.ws.ID, po.ID)
	if err != nil || got.Lines[0].Outstanding() != 40 || got.Status != POStatusPartlyReceived {
		t.Fatalf("after sixty: %+v, %v", got, err)
	}

	// Cancel only the remainder: the sixty stay received.
	c, err := CancelPurchaseOrder(ctx, f.pool, f.ws.ID, po.ID, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	l := c.Lines[0]
	if c.Status != POStatusCancelled || l.ReceivedUnits != 60 || l.CancelledUnits != 40 || l.Outstanding() != 0 {
		t.Fatalf("after cancelling: %+v", c)
	}
	if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, p.ID); n != 60 {
		t.Fatalf("stock %d after cancelling the remainder, want 60", n)
	}
	f.agree(t, p, po, "after cancelling the remainder")
	rec, err := ReconcilePurchaseOrder(ctx, f.pool, f.ws.ID, po.ID)
	if err != nil || rec.OutstandingUnits != 0 || rec.ReceivedUnits != 60 || rec.CancelledUnits != 40 || rec.ReceivedCents != 60*1000 {
		t.Fatalf("reconciliation after cancelling: %+v, %v", rec, err)
	}
	// Cancelling again changes nothing; nothing more can be received.
	if again, err := CancelPurchaseOrder(ctx, f.pool, f.ws.ID, po.ID, f.actor); err != nil || again.Lines[0].CancelledUnits != 40 {
		t.Fatalf("cancelling twice: %+v, %v", again, err)
	}
	if _, err := f.receive(po, 1, poKey("cancel-recv-late"), f.actor); !errors.Is(err, ErrPOState) {
		t.Fatalf("receiving on a cancelled order = %v, want ErrPOState", err)
	}
	// A retry of the delivery that did arrive is still an answer, not an error.
	if r, err := f.receive(po, 60, key, f.actor); err != nil || !r.Duplicate {
		t.Fatalf("retrying the earlier delivery: dup %v, %v", r.Duplicate, err)
	}

	// A fully received order cannot be cancelled.
	q := f.poProduct(t, "ONE", 0, 0, 0)
	full := f.order(t, q, 1, 100)
	if _, err := f.receive(full, 1, poKey("cancel-recv-one"), f.actor); err != nil {
		t.Fatal(err)
	}
	if _, err := CancelPurchaseOrder(ctx, f.pool, f.ws.ID, full.ID, f.actor); !errors.Is(err, ErrPOState) {
		t.Fatalf("cancelling a received order = %v, want ErrPOState", err)
	}
}

func TestPurchaseOrderPermissionsAndIsolation(t *testing.T) {
	f := newPOFixture(t, "ak05perm")
	ctx := context.Background()
	staff := f.member(t, fmt.Sprintf("po-staff-%d@example.test", time.Now().UnixNano()))
	p := f.poProduct(t, "PERM", 0, 0, 0)

	// Staff cannot set up suppliers, create, approve, send, cancel or bill.
	if _, err := CreateSupplier(ctx, f.pool, f.ws.ID, SupplierInput{Name: "Staff Supplier"}, staff); !errors.Is(err, ErrNotManager) {
		t.Fatalf("staff creating a supplier = %v", err)
	}
	in := PurchaseOrderInput{SupplierID: f.supplier.ID, Key: poKey("perm-create"), Lines: []POLineInput{{ProductID: p.ID, Units: 5, UnitCostCents: 100}}}
	if _, err := CreatePurchaseOrder(ctx, f.pool, f.ws.ID, in, staff); !errors.Is(err, ErrNotManager) {
		t.Fatalf("staff creating an order = %v", err)
	}
	po, err := CreatePurchaseOrder(ctx, f.pool, f.ws.ID, in, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApprovePurchaseOrder(ctx, f.pool, f.ws.ID, po.ID, staff); !errors.Is(err, ErrNotManager) {
		t.Fatalf("staff approving = %v", err)
	}
	if _, err := SendPurchaseOrder(ctx, f.pool, f.ws.ID, po.ID, staff); !errors.Is(err, ErrNotManager) {
		t.Fatalf("staff sending = %v", err)
	}
	if _, err := CancelPurchaseOrder(ctx, f.pool, f.ws.ID, po.ID, staff); !errors.Is(err, ErrNotManager) {
		t.Fatalf("staff cancelling = %v", err)
	}
	// Nothing can be received against a draft, by anyone.
	if _, err := f.receive(po, 1, poKey("perm-recv-draft"), f.actor); !errors.Is(err, ErrPOState) {
		t.Fatalf("receiving against a draft = %v, want ErrPOState", err)
	}
	if _, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 500, Key: poKey("perm-bill-draft")}, f.actor); !errors.Is(err, ErrPOState) {
		t.Fatalf("billing a draft = %v, want ErrPOState", err)
	}
	if po, err = ApprovePurchaseOrder(ctx, f.pool, f.ws.ID, po.ID, f.actor); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 500, Key: poKey("perm-bill-staff")}, staff); !errors.Is(err, ErrNotManager) {
		t.Fatalf("staff recording a bill = %v", err)
	}
	// Staff can receive a delivery.
	if r, err := f.receive(po, 5, poKey("perm-recv-staff"), staff); err != nil || r.Order.Status != POStatusReceived {
		t.Fatalf("staff receiving: %+v, %v", r.Order, err)
	}

	// Another business sees none of it.
	other := f.other
	otherOwner := domain.User{ID: other.CreatedBy}
	if _, err := GetPurchaseOrder(ctx, f.pool, other.ID, po.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reading another business's order = %v", err)
	}
	if _, err := ReceivePurchaseOrder(ctx, f.pool, other.ID, po.ID, POReceiveInput{Lines: []POReceiveLine{{LineID: po.Lines[0].ID, Units: 1}}, Key: poKey("iso-recv")}, otherOwner); !errors.Is(err, ErrNotFound) {
		t.Fatalf("receiving into another business = %v", err)
	}
	if _, err := ReceivePurchaseOrder(ctx, f.pool, f.ws.ID, po.ID, POReceiveInput{Lines: []POReceiveLine{{LineID: po.Lines[0].ID, Units: 1}}, Key: poKey("iso-recv2")}, otherOwner); !errors.Is(err, ErrNotMember) {
		t.Fatalf("a stranger receiving = %v, want ErrNotMember", err)
	}
	if _, err := ApprovePurchaseOrder(ctx, f.pool, other.ID, po.ID, otherOwner); !errors.Is(err, ErrNotFound) {
		t.Fatalf("approving another business's order = %v", err)
	}
	if _, err := CreatePurchaseOrder(ctx, f.pool, other.ID, PurchaseOrderInput{SupplierID: f.supplier.ID, Key: poKey("iso-create"),
		Lines: []POLineInput{{ProductID: p.ID, Units: 1, UnitCostCents: 1}}}, otherOwner); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ordering from another business's supplier = %v", err)
	}
	if _, err := SupplierBalanceFor(ctx, f.pool, other.ID, f.supplier.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another business's supplier balance = %v", err)
	}
	if list, err := ListPurchaseOrders(ctx, f.pool, other.ID, 0, 50); err != nil || len(list) != 0 {
		t.Fatalf("another business lists %d orders, err %v", len(list), err)
	}
}

func TestPurchaseOrderValidationAndReorderDraft(t *testing.T) {
	f := newPOFixture(t, "ak05valid")
	ctx := context.Background()
	p := f.poProduct(t, "LOW", 1, 5, 1.50)
	f.poProduct(t, "FINE", 50, 5, 1.00) // well stocked: never suggested

	bad := []POLineInput{{ProductID: p.ID, Units: 1, UnitCostCents: 100}, {ProductID: p.ID, Units: 2, UnitCostCents: 100}}
	if _, err := CreatePurchaseOrder(ctx, f.pool, f.ws.ID, PurchaseOrderInput{SupplierID: f.supplier.ID, Lines: bad, Key: poKey("valid-dup")}, f.actor); !errors.Is(err, ErrPOLines) {
		t.Fatalf("the same product twice = %v, want ErrPOLines", err)
	}
	for _, l := range []POLineInput{{ProductID: p.ID, Units: 0, UnitCostCents: 100}, {ProductID: p.ID, Units: 1, UnitCostCents: -1}} {
		if _, err := CreatePurchaseOrder(ctx, f.pool, f.ws.ID, PurchaseOrderInput{SupplierID: f.supplier.ID, Lines: []POLineInput{l}, Key: poKey("valid-line")}, f.actor); !errors.Is(err, ErrPOLines) {
			t.Fatalf("line %+v = %v, want ErrPOLines", l, err)
		}
	}
	if _, err := CreatePurchaseOrder(ctx, f.pool, f.ws.ID, PurchaseOrderInput{SupplierID: f.supplier.ID, Key: "short"}, f.actor); !errors.Is(err, ErrPOKey) {
		t.Fatalf("a short key = %v, want ErrPOKey", err)
	}

	// The reorder list becomes a draft: the low product only, at its cost.
	draft, err := CreateDraftFromReorder(ctx, f.pool, f.ws.ID, f.supplier.ID, nil, poKey("valid-reorder"), f.actor)
	if err != nil {
		t.Fatal(err)
	}
	if draft.Status != POStatusDraft || len(draft.Lines) != 1 || draft.Lines[0].ProductID != p.ID ||
		draft.Lines[0].OrderedUnits != 9 || draft.Lines[0].UnitCostCents != 150 {
		t.Fatalf("reorder draft = %+v, want LOW x 9 at $1.50 (twice the level of 5, less 1 on hand)", draft)
	}
	if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, p.ID); n != 1 {
		t.Fatalf("a reorder draft changed stock to %d", n)
	}

	// With the draft approved, what is on order counts: nothing left to reorder.
	if _, err := ApprovePurchaseOrder(ctx, f.pool, f.ws.ID, draft.ID, f.actor); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateDraftFromReorder(ctx, f.pool, f.ws.ID, f.supplier.ID, nil, poKey("valid-reorder-2"), f.actor); !errors.Is(err, ErrNoReorder) {
		t.Fatalf("reordering what is already on order = %v, want ErrNoReorder", err)
	}

	// An archived supplier takes no new orders, keeps its old ones, and its name is free again.
	if err := ArchiveSupplier(ctx, f.pool, f.ws.ID, f.supplier.ID, f.actor); err != nil {
		t.Fatal(err)
	}
	if err := ArchiveSupplier(ctx, f.pool, f.ws.ID, f.supplier.ID, f.actor); err != nil {
		t.Fatalf("archiving twice: %v", err)
	}
	if _, err := CreatePurchaseOrder(ctx, f.pool, f.ws.ID, PurchaseOrderInput{SupplierID: f.supplier.ID, Key: poKey("valid-archived"),
		Lines: []POLineInput{{ProductID: p.ID, Units: 1, UnitCostCents: 100}}}, f.actor); !errors.Is(err, ErrSupplierArchived) {
		t.Fatalf("ordering from an archived supplier = %v, want ErrSupplierArchived", err)
	}
	if got, err := GetPurchaseOrder(ctx, f.pool, f.ws.ID, draft.ID); err != nil || got.SupplierName != "Acme Wholesale" {
		t.Fatalf("the archived supplier's order: %+v, %v", got, err)
	}
	if _, err := CreateSupplier(ctx, f.pool, f.ws.ID, SupplierInput{Name: "acme  wholesale"}, f.actor); err != nil {
		t.Fatalf("reusing an archived supplier's name: %v", err)
	}
	if _, err := CreateSupplier(ctx, f.pool, f.ws.ID, SupplierInput{Name: "ACME WHOLESALE"}, f.actor); !errors.Is(err, ErrSupplierExists) {
		t.Fatalf("a second live supplier with the same name = %v, want ErrSupplierExists", err)
	}
}

// Duplicate and concurrent submissions: a delivery form, an order form and
// a bill form each take effect once however many times, and however many at
// once, they are submitted; two deliveries at once cannot pass the quantity
// ordered.
func TestPurchaseOrderDuplicateAndConcurrentSubmissions(t *testing.T) {
	f := newPOFixture(t, "ak05race")
	ctx := context.Background()
	p := f.poProduct(t, "RACE", 0, 0, 1.00)
	po := f.order(t, p, 10, 100)

	run := func(n int, fn func(i int)) {
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				fn(i)
			}(i)
		}
		wg.Wait()
	}

	// One delivery form submitted eight times at once receives once.
	key := poKey("race-same")
	var mu sync.Mutex
	fresh, dups := 0, 0
	run(8, func(int) {
		r, err := f.receive(po, 4, key, f.actor)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case err != nil:
			t.Errorf("same-key delivery: %v", err)
		case r.Duplicate:
			dups++
		default:
			fresh++
		}
	})
	if fresh != 1 || dups != 7 {
		t.Fatalf("same key: %d received and %d replayed, want 1 and 7", fresh, dups)
	}
	if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, p.ID); n != 4 {
		t.Fatalf("stock %d after one delivery submitted eight times, want 4", n)
	}

	// Six are still outstanding. Five different deliveries of four at once:
	// exactly one fits; the rest are refused and change nothing.
	ok, over := 0, 0
	run(5, func(i int) {
		_, err := f.receive(po, 4, poKey(fmt.Sprintf("race-diff%d", i)), f.actor)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrOverReceipt):
			over++
		default:
			t.Errorf("concurrent delivery: %v", err)
		}
	})
	if ok != 1 || over != 4 {
		t.Fatalf("five deliveries of four against six outstanding: %d received, %d refused; want 1 and 4", ok, over)
	}
	got, err := GetPurchaseOrder(ctx, f.pool, f.ws.ID, po.ID)
	if err != nil || got.Lines[0].ReceivedUnits != 8 || got.Lines[0].Outstanding() != 2 || got.Status != POStatusPartlyReceived {
		t.Fatalf("after the race: %+v, %v", got, err)
	}
	if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, p.ID); n != 8 {
		t.Fatalf("stock %d after the race, want 8", n)
	}
	f.agree(t, p, po, "after concurrent deliveries")

	// One order form submitted six times at once makes one order.
	createKey := poKey("race-create")
	ids := make([]int64, 6)
	run(6, func(i int) {
		o, err := CreatePurchaseOrder(ctx, f.pool, f.ws.ID, PurchaseOrderInput{
			SupplierID: f.supplier.ID, Key: createKey, Lines: []POLineInput{{ProductID: p.ID, Units: 3, UnitCostCents: 100}},
		}, f.actor)
		if err != nil {
			t.Errorf("concurrent create: %v", err)
			return
		}
		ids[i] = o.ID
	})
	for _, id := range ids {
		if id != ids[0] || id == 0 {
			t.Fatalf("one form made orders %v", ids)
		}
	}
	if n := f.count(t, `SELECT count(*) FROM purchase_orders WHERE workspace_id = $1 AND request_key = $2`, f.ws.ID, createKey); n != 1 {
		t.Fatalf("%d orders for one form key, want 1", n)
	}

	// One bill form submitted six times at once posts one journal.
	billKey := poKey("race-bill")
	run(6, func(int) {
		if _, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 800, InvoiceRef: "INV-RACE", Key: billKey}, f.actor); err != nil {
			t.Errorf("concurrent bill: %v", err)
		}
	})
	if n := f.count(t, `SELECT count(*) FROM purchase_order_bills WHERE workspace_id = $1 AND po_id = $2`, f.ws.ID, po.ID); n != 1 {
		t.Fatalf("%d bills for one form key, want 1", n)
	}
	if n := f.count(t, `SELECT count(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2`, f.ws.ID, "receipt:po-bill-"+fmt.Sprint(po.ID)+"-"+billKey); n != 1 {
		t.Fatalf("%d journals for one bill, want 1", n)
	}
	if pay := f.ledgerNet(t, f.ws.ID, "2100"); pay != -800 {
		t.Fatalf("accounts payable %d, want -800", pay)
	}
}

func TestPurchaseOrderLineHelpers(t *testing.T) {
	l := POLine{OrderedUnits: 10, ReceivedUnits: 6, CancelledUnits: 1}
	if l.Outstanding() != 3 {
		t.Fatalf("outstanding = %d, want 3", l.Outstanding())
	}
	o := PurchaseOrder{Number: 7, Lines: []POLine{l, {OrderedUnits: 2, UnitCostCents: 250}}}
	if o.Label() != "PO-0007" || o.OutstandingUnits() != 5 || o.OrderedCents() != 500 {
		t.Fatalf("label %s outstanding %d cents %d", o.Label(), o.OutstandingUnits(), o.OrderedCents())
	}
}

// kinds counts discrepancies by kind.
func discrepancyKinds(t *testing.T, f poFixture) map[string]int {
	t.Helper()
	found, err := InventoryDiscrepancies(context.Background(), f.pool, f.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, d := range found {
		out[d.Kind]++
	}
	return out
}

func TestInventoryDiscrepanciesFindDrift(t *testing.T) {
	f := newPOFixture(t, "ak05drift")
	ctx := context.Background()
	p := f.poProduct(t, "DRIFT", 4, 0, 1.00)
	po := f.order(t, p, 5, 200)
	if _, err := f.receive(po, 3, poKey("drift-recv"), f.actor); err != nil {
		t.Fatal(err)
	}
	if k := discrepancyKinds(t, f); len(k) != 0 {
		t.Fatalf("a clean business reported %v", k)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(when string, want map[string]int) {
		t.Helper()
		got := discrepancyKinds(t, f)
		if len(got) != len(want) {
			t.Fatalf("%s: reported %v, want %v", when, got, want)
		}
		for k, n := range want {
			if got[k] != n {
				t.Fatalf("%s: reported %v, want %v", when, got, want)
			}
		}
	}

	// Stock changed with no movement.
	exec(`UPDATE products SET stock_quantity = stock_quantity + 5 WHERE id = $1`, p.ID)
	expect("stock edited outside the log", map[string]int{DiscStockVsMovements: 1})
	exec(`UPDATE products SET stock_quantity = stock_quantity - 5 WHERE id = $1`, p.ID)

	// A movement whose balance does not follow from the one before.
	exec(`UPDATE stock_movements SET balance = balance + 1 WHERE id = (SELECT max(id) FROM stock_movements WHERE product_id = $1)`, p.ID)
	expect("a broken balance chain", map[string]int{DiscBalanceChain: 1})
	exec(`UPDATE stock_movements SET balance = balance - 1 WHERE id = (SELECT max(id) FROM stock_movements WHERE product_id = $1)`, p.ID)

	// An order line that counts a unit its receipts do not.
	exec(`UPDATE purchase_order_lines SET received_units = received_units - 1 WHERE po_id = $1`, po.ID)
	expect("an order line miscount", map[string]int{DiscOrderLineUnits: 1})
	exec(`UPDATE purchase_order_lines SET received_units = received_units + 1 WHERE po_id = $1`, po.ID)

	// A receipt whose movement changed stock by a different amount.
	exec(`UPDATE stock_movements SET change = change + 1, balance = balance + 1 WHERE id = (SELECT movement_id FROM stock_receipts WHERE product_id = $1)`, p.ID)
	expect("a receipt and movement that disagree", map[string]int{DiscStockVsMovements: 1, DiscReceiptMovement: 1})
	exec(`UPDATE stock_movements SET change = change - 1, balance = balance - 1 WHERE id = (SELECT movement_id FROM stock_receipts WHERE product_id = $1)`, p.ID)

	if k := discrepancyKinds(t, f); len(k) != 0 {
		t.Fatalf("after putting everything back: %v", k)
	}
	// Another business's drift is not this one's.
	if found, err := InventoryDiscrepancies(ctx, f.pool, f.other.ID); err != nil || len(found) != 0 {
		t.Fatalf("another business reported %v, err %v", found, err)
	}
}

// Editing or archiving a product, or archiving the supplier, leaves what
// was ordered, received and billed exactly as it was.
func TestPurchaseOrderHistorySurvivesProductAndSupplierChanges(t *testing.T) {
	f := newPOFixture(t, "ak05history")
	ctx := context.Background()
	p := f.poProduct(t, "KEEP", 0, 20, 0)
	po := f.order(t, p, 8, 250)
	if _, err := f.receive(po, 5, poKey("hist-recv"), f.actor); err != nil {
		t.Fatal(err)
	}
	bill, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 1250, InvoiceRef: "H-1", Key: poKey("hist-bill")}, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	// 5 on hand and 3 still on order are under the level of 20: it is suggested.
	if s, err := ReorderSuggestions(ctx, f.pool, f.ws.ID); err != nil || len(s) != 1 || s[0].ProductID != p.ID || s[0].OnOrder != 3 {
		t.Fatalf("before the changes: %+v, %v", s, err)
	}
	before, err := GetPurchaseOrder(ctx, f.pool, f.ws.ID, po.ID)
	if err != nil {
		t.Fatal(err)
	}
	recBefore, err := ReconcilePurchaseOrder(ctx, f.pool, f.ws.ID, po.ID)
	if err != nil {
		t.Fatal(err)
	}

	// The product is repriced, renamed and archived; the supplier is archived.
	if _, err := f.pool.Exec(ctx, `UPDATE products SET cost = 9.99, price = 19.99, name = 'Renamed', status = 'archived' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := ArchiveSupplier(ctx, f.pool, f.ws.ID, f.supplier.ID, f.actor); err != nil {
		t.Fatal(err)
	}
	after, err := GetPurchaseOrder(ctx, f.pool, f.ws.ID, po.ID)
	if err != nil {
		t.Fatal(err)
	}
	l, b := after.Lines[0], before.Lines[0]
	if l.UnitCostCents != b.UnitCostCents || l.OrderedUnits != b.OrderedUnits || l.ReceivedUnits != b.ReceivedUnits || after.Status != before.Status {
		t.Fatalf("the order changed with its product: before %+v after %+v", before, after)
	}
	recAfter, err := ReconcilePurchaseOrder(ctx, f.pool, f.ws.ID, po.ID)
	if err != nil || recAfter != recBefore {
		t.Fatalf("reconciliation changed: %+v then %+v, err %v", recBefore, recAfter, err)
	}
	if n := f.count(t, `SELECT count(*) FROM stock_receipts WHERE product_id = $1 AND po_line_id IS NOT NULL AND pack_cost = 2.50`, p.ID); n != 1 {
		t.Fatalf("the receipt kept %d of its $2.50 cost rows, want 1", n)
	}
	if n := f.count(t, `SELECT count(*) FROM purchase_order_bills WHERE bill_key = $1 AND cents = 1250`, bill.BillKey); n != 1 {
		t.Fatalf("the bill is gone: %d", n)
	}
	// An archived product leaves the reorder list; its history stays.
	if s, err := ReorderSuggestions(ctx, f.pool, f.ws.ID); err != nil || len(s) != 0 {
		t.Fatalf("an archived product was suggested: %+v, %v", s, err)
	}
	// Republished, it is back on the list, and the order is as it was.
	if _, err := f.pool.Exec(ctx, `UPDATE products SET status = 'active' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if s, err := ReorderSuggestions(ctx, f.pool, f.ws.ID); err != nil || len(s) != 1 || s[0].ProductID != p.ID || s[0].OnOrder != 3 {
		t.Fatalf("republished: %+v, %v", s, err)
	}
	if again, err := GetPurchaseOrder(ctx, f.pool, f.ws.ID, po.ID); err != nil || again.Lines[0].ReceivedUnits != 5 || again.Lines[0].UnitCostCents != 250 {
		t.Fatalf("after republishing: %+v, %v", again, err)
	}
	if k := discrepancyKinds(t, f); len(k) != 0 {
		t.Fatalf("history changes caused drift: %v", k)
	}
}

// #581's first case, without the accrual (receiving posts no journal yet,
// #578): order 50, receive 45 at $2.00 and the supplier bills 50. The shop
// does not owe for goods that have not arrived, so the bill is refused with
// the figures; the corrected $90.00 bill is accepted; and only 45 are on hand.
func TestBillCannotExceedWhatWasReceived(t *testing.T) {
	f := newPOFixture(t, "ak05match")
	ctx := context.Background()
	p := f.poProduct(t, "FIFTY", 0, 0, 0)
	po := f.order(t, p, 50, 200)
	if _, err := f.receive(po, 45, poKey("match-recv"), f.actor); err != nil {
		t.Fatal(err)
	}
	journals := func() int {
		return f.count(t, `SELECT count(*) FROM accounting_journals WHERE workspace_id = $1`, f.ws.ID)
	}
	bills := func() int {
		return f.count(t, `SELECT count(*) FROM purchase_order_bills WHERE workspace_id = $1`, f.ws.ID)
	}
	j0 := journals()

	// Billed for all 50 ($100.00) against $90.00 received: refused, nothing posted.
	_, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 10000, InvoiceRef: "M-100", Key: poKey("match-bill-50")}, f.actor)
	if !errors.Is(err, ErrBillExceedsReceived) {
		t.Fatalf("a bill for 50 against 45 received = %v, want ErrBillExceedsReceived", err)
	}
	if journals() != j0 || bills() != 0 {
		t.Fatalf("a refused bill left %d journals and %d bills", journals()-j0, bills())
	}
	// The supplier's corrected bill for the 45 received is accepted, once.
	good, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 9000, InvoiceRef: "M-100", Key: poKey("match-bill-45")}, f.actor)
	if err != nil || good.AheadCents != 0 {
		t.Fatalf("corrected bill: %+v, %v", good, err)
	}
	if _, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 9000, InvoiceRef: "m-100", Key: poKey("match-bill-again")}, f.actor); !errors.Is(err, ErrSupplierInvoiceUsed) {
		t.Fatalf("the same invoice again = %v, want ErrSupplierInvoiceUsed", err)
	}
	// Nothing more can be billed until more arrives.
	if _, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 100, InvoiceRef: "M-101", Key: poKey("match-bill-extra")}, f.actor); !errors.Is(err, ErrBillExceedsReceived) {
		t.Fatalf("a further bill with everything already billed = %v, want ErrBillExceedsReceived", err)
	}
	if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, p.ID); n != 45 {
		t.Fatalf("%d on hand, want 45", n)
	}
	// A bill-first delivery is accepted only on purpose, with a reason.
	ahead := POBillInput{Cents: 1000, InvoiceRef: "M-102", Key: poKey("match-bill-ahead"), AcceptAhead: true}
	if _, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, ahead, f.actor); !errors.Is(err, ErrBillAheadReason) {
		t.Fatalf("accepting a bill ahead of delivery with no reason = %v, want ErrBillAheadReason", err)
	}
	ahead.AheadReason = "Supplier invoiced the last five before shipping"
	b, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, ahead, f.actor)
	if err != nil || b.AheadCents != 1000 {
		t.Fatalf("bill accepted ahead of delivery: %+v, %v", b, err)
	}
	if n := f.count(t, `SELECT count(*) FROM purchase_order_bills WHERE id = $1 AND ahead_cents = 1000 AND ahead_reason <> ''`, b.ID); n != 1 {
		t.Fatalf("the accepted excess and its reason were not kept")
	}
	rec, err := ReconcilePurchaseOrder(ctx, f.pool, f.ws.ID, po.ID)
	if err != nil || rec.ReceivedCents != 9000 || rec.BilledCents != 10000 || rec.UnbilledCents != -1000 {
		t.Fatalf("reconciliation: %+v, %v (received $90.00, billed $100.00, billed ahead by $10.00)", rec, err)
	}
	f.checkBooksBalance(t, f.ws, "after matching bills")
}

// Once the books are closed through a date, a bill dated in that period is
// refused with a clear error and records nothing; a bill dated after it posts.
func TestBillInClosedPeriodIsRefused(t *testing.T) {
	f := newPOFixture(t, "ak05closed")
	ctx := context.Background()
	p := f.poProduct(t, "CLOSED", 0, 0, 0)
	po := f.order(t, p, 4, 500)
	if _, err := f.receive(po, 4, poKey("closed-recv"), f.actor); err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC()
	if err := accounting.CloseBooks(ctx, f.pool, int64(f.ws.ID), int64(f.actor.ID), today); err != nil {
		t.Fatalf("close books: %v", err)
	}
	if _, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 2000, InvoiceRef: "C-1", On: today, Key: poKey("closed-bill")}, f.actor); !errors.Is(err, ErrBillPeriodClosed) {
		t.Fatalf("a bill dated in a closed period = %v, want ErrBillPeriodClosed", err)
	}
	if n := f.count(t, `SELECT count(*) FROM purchase_order_bills WHERE workspace_id = $1`, f.ws.ID); n != 0 {
		t.Fatalf("a refused bill left %d bill rows", n)
	}
	// Dated after the close, the same invoice is accepted.
	if _, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 2000, InvoiceRef: "C-1", On: today.AddDate(0, 0, 1), Key: poKey("closed-bill-2")}, f.actor); err != nil {
		t.Fatalf("a bill dated after the close: %v", err)
	}
	// Receiving is stock, not books: it is never blocked by a closed period.
	q := f.poProduct(t, "CLOSED2", 0, 0, 0)
	po2 := f.order(t, q, 2, 100)
	if _, err := f.receive(po2, 2, poKey("closed-recv-2"), f.actor); err != nil {
		t.Fatalf("receiving with the books closed: %v", err)
	}
}
