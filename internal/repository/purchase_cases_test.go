package repository

// #1743: order lines that count cases, on a real database. Only these tests
// make such a line: no form offers one yet.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

type caseFixture struct {
	poFixture
	t *testing.T
}

func newCaseFixture(t *testing.T, tag string) caseFixture {
	return caseFixture{newPOFixture(t, tag), t}
}

// sent makes, approves and sends an order that was expected yesterday.
func (f caseFixture) sent(lines ...POLineInput) PurchaseOrder {
	f.t.Helper()
	ctx := context.Background()
	late := time.Now().AddDate(0, 0, -2)
	o, err := CreatePurchaseOrder(ctx, f.pool, f.ws.ID, PurchaseOrderInput{SupplierID: f.supplier.ID, Key: poKey("cases-order"), ExpectedOn: &late, Lines: lines}, f.actor)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err = ApprovePurchaseOrder(ctx, f.pool, f.ws.ID, o.ID, f.actor); err != nil {
		f.t.Fatal(err)
	}
	if o, err = SendPurchaseOrder(ctx, f.pool, f.ws.ID, o.ID, f.actor); err != nil {
		f.t.Fatal(err)
	}
	return o
}

func (f caseFixture) has(p domain.Product, stock int, costCents int64) {
	f.t.Helper()
	got, err := NewProductRepository(f.repos).Get(context.Background(), f.ws.ID, p.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	if got.StockQuantity != stock || domain.Cents(got.Cost) != costCents {
		f.t.Errorf("%s: stock %d at %.2f, want %d at %d cents", p.SKU, got.StockQuantity, got.Cost, stock, costCents)
	}
}

// onOrder checks what every reader of open orders says is still to come of a
// product, in single units. The order is the only open one.
func (f caseFixture) onOrder(when string, p domain.Product, units int, cents int64) {
	f.t.Helper()
	ctx := context.Background()
	list, err := ReorderSuggestions(ctx, f.pool, f.ws.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	found := false
	for _, s := range list {
		if s.ProductID != p.ID {
			continue
		}
		found = true
		if s.OnOrder != units || s.Units != 2*s.Level-s.Stock-units {
			f.t.Errorf("%s: the reorder list has %d on order and suggests %d, want %d on order", when, s.OnOrder, s.Units, units)
		}
	}
	if !found {
		f.t.Errorf("%s: not on the reorder list", when)
	}
	facts, err := NewAdviceRepository(f.pool).Facts(ctx, f.ws.ID, f.actor.ID, time.Now())
	if err != nil {
		f.t.Fatal(err)
	}
	found = false
	for _, a := range facts.Products {
		if a.ID != p.ID {
			continue
		}
		found = true
		if int(a.OnOrder) != units || a.Unsent != 0 {
			f.t.Errorf("%s: the recommendations have %d on order and %d unsent, want %d", when, a.OnOrder, a.Unsent, units)
		}
	}
	if !found {
		f.t.Errorf("%s: the recommendations don't know the product", when)
	}
	switch {
	case units == 0 && len(facts.LateOrders) != 0:
		f.t.Errorf("%s: late orders %+v, want none", when, facts.LateOrders)
	case units != 0 && (len(facts.LateOrders) != 1 || int(facts.LateOrders[0].Units) != units || facts.LateOrders[0].CostCents != cents):
		f.t.Errorf("%s: late orders %+v, want %d units worth %d", when, facts.LateOrders, units, cents)
	}
	orders, err := SupplierOrders(ctx, f.pool, f.ws.ID, f.supplier.ID, 10)
	if err != nil || len(orders) != 1 || orders[0].Outstanding != units {
		f.t.Errorf("%s: the supplier's orders %+v, %v, want %d expected", when, orders, err, units)
	}
	one := f.balance()
	many, err := SupplierBalancesFor(ctx, f.pool, f.ws.ID, []int64{f.supplier.ID})
	if err != nil || one.OnOrderCents != cents || many[f.supplier.ID] != one {
		f.t.Errorf("%s: balance %+v and %+v, %v, want %d on order", when, one, many, err, cents)
	}
}

func (f caseFixture) balance() SupplierBalance {
	f.t.Helper()
	b, err := SupplierBalanceFor(context.Background(), f.pool, f.ws.ID, f.supplier.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}

func (f caseFixture) reconcile(po PurchaseOrder) POReconciliation {
	f.t.Helper()
	r, err := ReconcilePurchaseOrder(context.Background(), f.pool, f.ws.ID, po.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

// sound checks stock, movements, receipts and order lines against each other
// and that the books balance.
func (f caseFixture) sound(when string) {
	f.t.Helper()
	if found, err := InventoryDiscrepancies(context.Background(), f.pool, f.ws.ID); err != nil || len(found) != 0 {
		f.t.Errorf("%s: discrepancies %+v, %v", when, found, err)
	}
	f.checkBooksBalance(f.t, f.ws, when)
}

func (f caseFixture) bill(po PurchaseOrder, cents int64, ref string) POBill {
	f.t.Helper()
	b, err := RecordSupplierBill(context.Background(), f.pool, f.ws.ID, po.ID, POBillInput{Cents: cents, InvoiceRef: ref, Key: poKey("cases-bill")}, f.actor)
	if err != nil || b.AheadCents != 0 {
		f.t.Fatalf("bill of %d: %+v, %v", cents, b, err)
	}
	return b
}

// The issue's example: 2 cases of 12 at $25.00 a case, where a unit is
// $2.0833...
func TestCaseLineIsExactMoneyAndRightStock(t *testing.T) {
	f := newCaseFixture(t, "cases")
	p := f.poProduct(t, "SODA", 10, 40, 2)
	inv0, pay0 := f.ledgerNet(t, f.ws.ID, "1160"), f.ledgerNet(t, f.ws.ID, "2100")
	po := f.sent(POLineInput{ProductID: p.ID, Units: 2, UnitCostCents: 2500, PackUnits: 12})
	if l := po.Lines[0]; po.OrderedCents() != 5000 || !l.ByCase() || l.OrderedUnits != 2 || l.StockOrdered() != 24 || l.Outstanding() != 2 || po.OutstandingUnits() != 24 {
		t.Fatalf("order %d cents, line %+v", po.OrderedCents(), l)
	}
	f.onOrder("ordered", p, 24, 5000)

	key := poKey("cases-first")
	got, err := f.receive(po, 1, key, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	if l := got.Order.Lines[0]; got.Order.Status != POStatusPartlyReceived || l.ReceivedUnits != 1 || l.StockReceived() != 12 || l.StockOutstanding() != 12 {
		t.Errorf("after one case: %s %+v", got.Order.Status, l)
	}
	rc := got.Receipts[0]
	if rc.PackName != "Case of 12" || rc.PackUnits != 12 || rc.Packs != 1 || rc.Units != 12 || *rc.PackCost != 25 || *rc.UnitCost != 2.0833 {
		t.Errorf("receipt %+v (%v a case, %v a unit)", rc, *rc.PackCost, *rc.UnitCost)
	}
	if n := f.count(t, `SELECT count(*) FROM stock_receipts WHERE workspace_id = $1 AND pack_id IS NULL AND pack_units = 12`, f.ws.ID); n != 1 {
		t.Errorf("%d receipts of a case with no product pack, want 1", n)
	}
	var note string
	if err := f.pool.QueryRow(context.Background(), `SELECT note FROM stock_movements WHERE id = $1`, rc.MovementID).Scan(&note); err != nil || note != "1 × Case of 12 · Ref PO-0001 slip-1 · $25.00 per Case of 12" {
		t.Errorf("stock history says %q, %v", note, err)
	}
	// 10 at 2.00 and 25.00 of goods are 45.00 over 22: 2.0454, so 2.05. From
	// a unit cost rounded to 2.08 it would be 44.96 over 22, 2.04.
	f.has(p, 22, 205)
	if r := f.reconcile(po); r.OrderedUnits != 24 || r.ReceivedUnits != 12 || r.OutstandingUnits != 12 || r.OrderedCents != 5000 || r.ReceivedCents != 2500 || r.UnbilledCents != 2500 {
		t.Errorf("one case received: %+v", r)
	}
	f.onOrder("one case received", p, 12, 2500)
	f.sound("one case received")

	// The same form again receives nothing, and a bill for the case is not
	// ahead of the delivery.
	if again, err := f.receive(po, 1, key, f.actor); err != nil || !again.Duplicate || again.Order.Lines[0].ReceivedUnits != 1 {
		t.Errorf("the same delivery again: %+v, %v", again, err)
	}
	f.has(p, 22, 205)
	f.bill(po, 2500, "INV-1")
	// Two more cases are one too many, and nothing of them arrives.
	if _, err := f.receive(po, 2, poKey("cases-over"), f.actor); !errors.Is(err, ErrOverReceipt) {
		t.Errorf("two cases with one expected: %v", err)
	}
	f.has(p, 22, 205)

	if got, err = f.receive(po, 1, poKey("cases-second"), f.actor); err != nil || got.Order.Status != POStatusReceived {
		t.Fatalf("second case: %+v, %v", got.Order, err)
	}
	// 22 at 2.05 are 45.10, with 25.00 70.10 over 34: 2.0617, so 2.06.
	f.has(p, 34, 206)
	f.bill(po, 2500, "INV-2")
	if r := f.reconcile(po); r.ReceivedUnits != 24 || r.OutstandingUnits != 0 || r.ReceivedCents != 5000 || r.BilledCents != 5000 || r.UnbilledCents != 0 {
		t.Errorf("all received and billed: %+v", r)
	}
	f.onOrder("all received", p, 0, 0)
	if b := f.balance(); b != (SupplierBalance{ReceivedCents: 5000, BilledCents: 5000, OwedCents: 5000}) {
		t.Errorf("supplier balance %+v", b)
	}
	if inv, pay := f.ledgerNet(t, f.ws.ID, "1160")-inv0, f.ledgerNet(t, f.ws.ID, "2100")-pay0; inv != 5000 || pay != -5000 {
		t.Errorf("the books moved inventory by %d and payables by %d, want 5000 and -5000", inv, pay)
	}
	f.sound("all received")
	if n := f.count(t, `SELECT count(*) FROM product_packs WHERE workspace_id = $1`, f.ws.ID); n != 0 {
		t.Errorf("buying by the case made %d packs the shop sells", n)
	}
}

func TestCaseLineBesideASingleUnitLine(t *testing.T) {
	f := newCaseFixture(t, "casesmix")
	ctx := context.Background()
	chips, gum := f.poProduct(t, "CHIPS", 0, 0, 0), f.poProduct(t, "GUM", 5, 0, 1)
	// 3 cases of 24 at 18.00 and 10 single units at 1.50.
	po := f.sent(POLineInput{ProductID: chips.ID, Units: 3, UnitCostCents: 1800, PackUnits: 24}, POLineInput{ProductID: gum.ID, Units: 10, UnitCostCents: 150})
	if po.OrderedCents() != 6900 || po.OutstandingUnits() != 82 || po.Lines[1].ByCase() || po.Lines[1].PackUnits != 1 {
		t.Fatalf("order: %+v", po)
	}
	// A case can cost something else than was ordered: here 18.60.
	charged := int64(1860)
	got, err := ReceivePurchaseOrder(ctx, f.pool, f.ws.ID, po.ID, POReceiveInput{Key: poKey("mix"), Lines: []POReceiveLine{
		{LineID: po.Lines[0].ID, Units: 1, UnitCostCents: &charged}, {LineID: po.Lines[1].ID, Units: 4}}}, f.actor)
	if err != nil || got.Order.Status != POStatusPartlyReceived || got.Order.OutstandingUnits() != 54 {
		t.Fatalf("part received: %+v, %v", got.Order, err)
	}
	if rc := got.Receipts[1]; rc.PackName != "" || rc.PackUnits != 1 || rc.Units != 4 {
		t.Errorf("single units received as %+v", rc)
	}
	f.has(chips, 24, 78) // 18.60 over 24 is 0.775
	f.has(gum, 9, 122)   // 5 at 1.00 and 4 at 1.50 are 11.00 over 9
	if r := f.reconcile(po); r.OrderedUnits != 82 || r.ReceivedUnits != 28 || r.OutstandingUnits != 54 || r.ReceivedCents != 2460 {
		t.Errorf("part received: %+v", r)
	}
	if b := f.balance(); b.OnOrderCents != 2*1800+6*150 {
		t.Errorf("on order %d, want 4500", b.OnOrderCents)
	}
	f.sound("part received")
	o, err := CancelPurchaseOrder(ctx, f.pool, f.ws.ID, po.ID, f.actor)
	if err != nil || o.Lines[0].CancelledUnits != 2 || o.Lines[1].CancelledUnits != 6 || o.OutstandingUnits() != 0 {
		t.Fatalf("cancelled: %+v, %v", o, err)
	}
	if r := f.reconcile(po); r.CancelledUnits != 54 || r.OutstandingUnits != 0 || r.ReceivedCents != 2460 {
		t.Errorf("cancelled: %+v", r)
	}
	f.sound("cancelled")
}

func TestCaseSizesOutOfRange(t *testing.T) {
	f := newCaseFixture(t, "casesizes")
	ctx := context.Background()
	p := f.poProduct(t, "MINTS", 0, 0, 0)
	var pack int
	if err := f.pool.QueryRow(ctx, `INSERT INTO product_packs (workspace_id, product_id, name, units, price) VALUES ($1, $2, 'Box', 12, 9) RETURNING id`, f.ws.ID, p.ID).Scan(&pack); err != nil {
		t.Fatal(err)
	}
	cost := int64(2500)
	for name, in := range map[string]ReceiptInput{
		"1 as a pack": {PackUnits: 1}, "negative": {PackUnits: -12}, "too large": {PackUnits: MaxPackUnits + 1}, "beside a product's pack": {PackUnits: 12, PackID: pack},
	} {
		in.Packs, in.PackCostCents, in.Key = 1, &cost, poKey("bad-size")
		if _, err := ReceiveStock(ctx, f.pool, f.ws.ID, p.ID, in, f.actor); !errors.Is(err, ErrReceiptPack) {
			t.Errorf("a receipt with a pack size %s: %v", name, err)
		}
	}
	for name, l := range map[string]POLineInput{
		"negative": {Units: 1, PackUnits: -12}, "too large": {Units: 1, PackUnits: MaxPackUnits + 1}, "too many units together": {Units: 101, PackUnits: MaxPackUnits},
	} {
		l.ProductID, l.UnitCostCents = p.ID, 2500
		if _, err := CreatePurchaseOrder(ctx, f.pool, f.ws.ID, PurchaseOrderInput{SupplierID: f.supplier.ID, Key: poKey("bad-line"), Lines: []POLineInput{l}}, f.actor); !errors.Is(err, ErrPOLines) {
			t.Errorf("an order line with a case size %s: %v", name, err)
		}
		if _, err := RecordPurchase(ctx, f.pool, f.ws.ID, DirectPurchaseInput{SupplierID: f.supplier.ID, Key: "bad-purchase-key-1", BillCents: 2500, Lines: []POLineInput{l}}, f.actor); !errors.Is(err, ErrPOLines) {
			t.Errorf("a purchase with a case size %s: %v", name, err)
		}
	}
	f.has(p, 0, 0)
	if n := f.count(t, `SELECT count(*) FROM purchase_orders WHERE workspace_id = $1`, f.ws.ID); n != 0 {
		t.Errorf("%d orders were made", n)
	}
	// The largest that is allowed, and the table's own limits.
	po := f.sent(POLineInput{ProductID: p.ID, Units: 100, UnitCostCents: 1, PackUnits: MaxPackUnits})
	for _, size := range []int{0, -1, MaxPackUnits + 1} {
		if _, err := f.pool.Exec(ctx, `UPDATE purchase_order_lines SET ordered_units = 1, pack_units = $2 WHERE id = $1`, po.Lines[0].ID, size); !poCheckViolation(err) {
			t.Errorf("the table took a case size of %d: %v", size, err)
		}
	}
	// A line written by the release before this one is single units.
	if _, err := f.pool.Exec(ctx, `INSERT INTO purchase_order_lines (workspace_id, po_id, product_id, ordered_units, unit_cost_cents) VALUES ($1, $2, $3, 7, 100)`,
		f.ws.ID, po.ID, f.poProduct(t, "OLD", 0, 0, 0).ID); err != nil {
		t.Fatal(err)
	}
	if o, err := GetPurchaseOrder(ctx, f.pool, f.ws.ID, po.ID); err != nil || o.Lines[1].PackUnits != 1 || o.Lines[1].StockOrdered() != 7 {
		t.Errorf("the previous release's line: %+v, %v", o.Lines, err)
	}
	// Undoing the migration would turn cases into units, so it refuses.
	files, _ := filepath.Glob("../../db/migrations/*_po_line_pack_units.down.sql")
	if len(files) != 1 {
		t.Fatal("no down migration")
	}
	sql, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(ctx) // other tests need the column
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, string(sql)); err == nil || !strings.Contains(err.Error(), "Some order lines count cases") {
		t.Errorf("the down migration ran over a case line: %v", err)
	}
}

func TestCaseLineOfAnotherBusiness(t *testing.T) {
	f := newCaseFixture(t, "casesmine")
	ctx := context.Background()
	p := f.poProduct(t, "THEIRS", 0, 0, 0)
	po := f.sent(POLineInput{ProductID: p.ID, Units: 2, UnitCostCents: 2500, PackUnits: 12})
	accounts := NewAccountRepository(f.repos)
	u, err := accounts.UpsertUser(ctx, fmt.Sprintf("cases-other-%d@example.test", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	var other int
	if err := f.pool.QueryRow(ctx, `INSERT INTO workspaces (name, created_by) VALUES ('Other shop', $1) RETURNING id`, u.ID).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, other, u.ID); err != nil {
		t.Fatal(err)
	}
	in := POReceiveInput{Key: poKey("stolen"), Lines: []POReceiveLine{{LineID: po.Lines[0].ID, Units: 1}}}
	if _, err := ReceivePurchaseOrder(ctx, f.pool, other, po.ID, in, u); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business received the order: %v", err)
	}
	if _, err := ReceivePurchaseOrder(ctx, f.pool, f.ws.ID, po.ID, in, u); !errors.Is(err, ErrNotMember) {
		t.Errorf("another business's owner received the order: %v", err)
	}
	// Nor through an order of its own that names the line.
	s, err := CreateSupplier(ctx, f.pool, other, SupplierInput{Name: "Their supplier"}, u)
	if err != nil {
		t.Fatal(err)
	}
	q, err := NewProductRepository(f.repos).Create(ctx, domain.Product{WorkspaceID: other, SKU: "MINE", Name: "Mine", Unit: "each", Status: domain.ProductStatusActive}, u)
	if err != nil {
		t.Fatal(err)
	}
	own, err := CreatePurchaseOrder(ctx, f.pool, other, PurchaseOrderInput{SupplierID: s.ID, Key: poKey("own"), Lines: []POLineInput{{ProductID: q.ID, Units: 1, PackUnits: 6}}}, u)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ApprovePurchaseOrder(ctx, f.pool, other, own.ID, u); err != nil {
		t.Fatal(err)
	}
	if _, err := ReceivePurchaseOrder(ctx, f.pool, other, own.ID, in, u); !errors.Is(err, ErrPOReceiveLine) {
		t.Errorf("another business's order received the line: %v", err)
	}
	f.has(p, 0, 0)
	if n := f.count(t, `SELECT count(*) FROM stock_receipts WHERE workspace_id = ANY($1)`, []int{f.ws.ID, other}); n != 0 {
		t.Errorf("%d receipts were made", n)
	}
}

// A purchase recorded in one step takes cases too: the $50.00 bill needs no
// "billed ahead".
func TestPurchaseInOneStepByTheCase(t *testing.T) {
	f := newCaseFixture(t, "casesbuy")
	ctx := context.Background()
	soda, gum := f.poProduct(t, "SODA", 0, 0, 0), f.poProduct(t, "GUM", 0, 0, 0)
	in := DirectPurchaseInput{SupplierID: f.supplier.ID, Key: "cases-purchase-key", InvoiceRef: "INV-9", BillCents: 5300, Lines: []POLineInput{
		{ProductID: soda.ID, Units: 2, UnitCostCents: 2500, PackUnits: 12}, {ProductID: gum.ID, Units: 3, UnitCostCents: 100}}}
	res, err := RecordPurchase(ctx, f.pool, f.ws.ID, in, f.actor)
	if err != nil || !res.Received || res.Bill == nil || res.Bill.AheadCents != 0 || res.Order.OrderedCents() != 5300 {
		t.Fatalf("purchase: %+v, %v", res, err)
	}
	f.has(soda, 24, 208)
	f.has(gum, 3, 100)
	if r := f.reconcile(res.Order); r.ReceivedUnits != 27 || r.UnbilledCents != 0 {
		t.Errorf("reconcile: %+v", r)
	}
	f.sound("bought by the case")
	in.Lines[1].PackUnits = 1 // single units either way
	if again, err := RecordPurchase(ctx, f.pool, f.ws.ID, in, f.actor); err != nil || !again.Repeated {
		t.Errorf("the same purchase again: %+v, %v", again, err)
	}
	in.Lines[0].PackUnits = 24
	if _, err := RecordPurchase(ctx, f.pool, f.ws.ID, in, f.actor); !errors.Is(err, ErrPurchaseFormUsed) {
		t.Errorf("another case size under the same key: %v", err)
	}
	f.has(soda, 24, 208)
}

// Drafts and approved orders are what the recommendations call unsent.
func TestCaseLineNotSentYet(t *testing.T) {
	f := newCaseFixture(t, "casesdraft")
	ctx := context.Background()
	p := f.poProduct(t, "WATER", 5, 0, 1)
	if _, err := CreatePurchaseOrder(ctx, f.pool, f.ws.ID, PurchaseOrderInput{SupplierID: f.supplier.ID, Key: poKey("draft-cases"),
		Lines: []POLineInput{{ProductID: p.ID, Units: 2, UnitCostCents: 2500, PackUnits: 12}}}, f.actor); err != nil {
		t.Fatal(err)
	}
	facts, err := NewAdviceRepository(f.pool).Facts(ctx, f.ws.ID, f.actor.ID, time.Now())
	if err != nil || len(facts.Products) != 1 || facts.Products[0].Unsent != 24 || facts.Products[0].OnOrder != 0 {
		t.Errorf("a draft of 2 cases of 12: %+v, %v", facts, err)
	}
}
