package repository

// #1733: a purchase recorded in one step, on a real database: a made-up
// 24-hour gas station with a kitchen, and a second business that must not
// reach any of it.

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

type buyFixture struct {
	poFixture
	coffee, buns, oil domain.Product
}

func newBuyFixture(t *testing.T, tag string) buyFixture {
	f := buyFixture{poFixture: newPOFixture(t, tag)}
	f.coffee = f.poProduct(t, "COFFEE", 10, 0, 4)
	f.buns = f.poProduct(t, "BUNS", 5, 0, 1)
	f.oil = f.poProduct(t, "OIL", 3, 0, 2)
	return f
}

// purchase is 10 coffees at 6.00, 20 buns at 1.00 and 5 oils at 4.00: 100.00.
func (f buyFixture) purchase(key, invoice string) DirectPurchaseInput {
	return DirectPurchaseInput{SupplierID: f.supplier.ID, Key: key, InvoiceRef: invoice, BillCents: 10000, Lines: []POLineInput{
		{ProductID: f.coffee.ID, Units: 10, UnitCostCents: 600}, {ProductID: f.buns.ID, Units: 20, UnitCostCents: 100}, {ProductID: f.oil.ID, Units: 5, UnitCostCents: 400}}}
}

func (f buyFixture) cash(t *testing.T) int64 {
	t.Helper()
	accounts, err := PayAccounts(context.Background(), f.pool, f.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	return accounts[0].ID
}

func (f buyFixture) buy(in DirectPurchaseInput) (DirectPurchase, error) {
	return RecordPurchase(context.Background(), f.pool, f.ws.ID, in, f.actor)
}

// records counts everything a purchase writes.
func (f buyFixture) records(t *testing.T, ws int) string {
	t.Helper()
	n := func(table string) int {
		return f.count(t, `SELECT count(*) FROM `+table+` WHERE workspace_id = $1`, ws)
	}
	return fmt.Sprintf("orders %d receipts %d movements %d bills %d journals %d payments %d suppliers %d", n("purchase_orders"), n("stock_receipts"),
		n("stock_movements"), n("purchase_order_bills"), n("accounting_journals"), n("accounting_bill_allocations"), n("suppliers"))
}

func (f buyFixture) has(t *testing.T, p domain.Product, stock int, costCents int64) {
	t.Helper()
	got, err := NewProductRepository(f.repos).Get(context.Background(), f.ws.ID, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.StockQuantity != stock || domain.Cents(got.Cost) != costCents || got.NotCounted {
		t.Errorf("%s: stock %d cost %.2f not counted %v, want %d at %d cents", p.SKU, got.StockQuantity, got.Cost, got.NotCounted, stock, costCents)
	}
}

func (f buyFixture) owed(t *testing.T) SupplierBalance {
	t.Helper()
	b, err := SupplierBalanceFor(context.Background(), f.pool, f.ws.ID, f.supplier.ID)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPurchaseInOneStepPaidInCash(t *testing.T) {
	f := newBuyFixture(t, "buypaid")
	in := f.purchase(poKey("paid"), "INV-1")
	in.PayAccountID = f.cash(t)
	res, err := f.buy(in)
	if err != nil || !res.Received || res.Bill == nil || !res.Paid || res.Repeated || res.Failed != "" || res.Order.Status != POStatusReceived {
		t.Fatalf("purchase = %+v, %v", res, err)
	}
	f.has(t, f.coffee, 20, 500) // 10 at 4.00 and 10 at 6.00
	f.has(t, f.buns, 25, 100)
	f.has(t, f.oil, 8, 325) // 3 at 2.00 and 5 at 4.00
	if b := f.owed(t); b != (SupplierBalance{ReceivedCents: 10000, BilledCents: 10000, SettledCents: 10000}) {
		t.Errorf("supplier balance = %+v", b)
	}
	if inv, cash, ap := f.ledgerNet(t, f.ws.ID, "1160"), f.ledgerNet(t, f.ws.ID, "1100"), f.ledgerNet(t, f.ws.ID, "2100"); inv != 10000 || cash != -10000 || ap != 0 {
		t.Errorf("inventory %d cash %d payables %d, want 10000, -10000 and 0", inv, cash, ap)
	}
	for _, p := range []domain.Product{f.coffee, f.buns, f.oil} {
		f.agree(t, p, res.Order, "after the purchase")
	}
	want := f.records(t, f.ws.ID)
	// The same form again, one after another and all at once, adds nothing.
	again, err := f.buy(in)
	if err != nil || !again.Repeated || again.Order.ID != res.Order.ID || again.Bill.ID != res.Bill.ID {
		t.Fatalf("again = %+v, %v", again, err)
	}
	if got := f.records(t, f.ws.ID); got != want {
		t.Errorf("sent twice: %s, want %s", got, want)
	}
	// The same form saying something else changes nothing either.
	for what, change := range map[string]func(*DirectPurchaseInput){
		"units":    func(d *DirectPurchaseInput) { d.Lines[0].Units = 11 },
		"cost":     func(d *DirectPurchaseInput) { d.Lines[1].UnitCostCents = 90 },
		"total":    func(d *DirectPurchaseInput) { d.BillCents = 9000 },
		"invoice":  func(d *DirectPurchaseInput) { d.InvoiceRef = "INV-2" },
		"supplier": func(d *DirectPurchaseInput) { d.SupplierID, d.SupplierName = 0, "Someone Else" },
	} {
		other := in
		other.Lines = append([]POLineInput(nil), in.Lines...)
		change(&other)
		if _, err := f.buy(other); !errors.Is(err, ErrPurchaseFormUsed) {
			t.Errorf("another %s under the same key: %v", what, err)
		}
	}
	if got := f.records(t, f.ws.ID); got != want {
		t.Errorf("after changed forms: %s, want %s", got, want)
	}
}

func TestPurchaseInOneStepAtOnce(t *testing.T) {
	f := newBuyFixture(t, "buyrace")
	in := f.purchase(poKey("race"), "INV-1")
	in.PayAccountID = f.cash(t)
	in.SupplierID, in.SupplierName = 0, "Night Owl Foods"
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if res, err := f.buy(in); err != nil {
				t.Errorf("%s: %v", res.Failed, err)
			}
		})
	}
	wg.Wait()
	f.has(t, f.coffee, 20, 500)
	// 3 opening movements and 3 received; one bill and one payment.
	if got, want := f.records(t, f.ws.ID), "orders 1 receipts 3 movements 6 bills 1 journals 2 payments 1 suppliers 2"; got != want {
		t.Errorf("sent six times at once: %s, want %s", got, want)
	}
	f.checkBooksBalance(t, f.ws, "after six at once")
}

func TestPurchaseInOneStepOwed(t *testing.T) {
	f := newBuyFixture(t, "buyowed")
	in := f.purchase(poKey("owed"), "")
	if res, err := f.buy(in); err != nil || res.Paid {
		t.Fatalf("purchase = %+v, %v", res, err)
	}
	if b := f.owed(t); b.OwedCents != 10000 || b.SettledCents != 0 {
		t.Errorf("supplier balance = %+v", b)
	}
	// Paid after all, from the same form: only the payment is added.
	in.PayAccountID = f.cash(t)
	if res, err := f.buy(in); err != nil || !res.Paid || res.Repeated {
		t.Fatalf("paying from the same form = %+v, %v", res, err)
	}
	if b := f.owed(t); b.OwedCents != 0 {
		t.Errorf("supplier balance once paid = %+v", b)
	}
	f.has(t, f.coffee, 20, 500)
	f.checkBooksBalance(t, f.ws, "after paying")
}

func TestPurchaseInOneStepBillRefused(t *testing.T) {
	f := newBuyFixture(t, "buyrefused")
	ctx := context.Background()
	if _, err := f.buy(f.purchase(poKey("first"), "INV-7")); err != nil {
		t.Fatal(err)
	}
	in := f.purchase(poKey("second"), " inv-7 ")
	in.PayAccountID = f.cash(t)
	res, err := f.buy(in)
	if !errors.Is(err, ErrSupplierInvoiceUsed) || res.Failed != PurchaseStepBill || !res.Received || res.Bill != nil || res.Paid {
		t.Fatalf("a repeated invoice number = %+v, %v", res, err)
	}
	f.has(t, f.buns, 45, 100) // the goods are in
	if rec, err := ReconcilePurchaseOrder(ctx, f.pool, f.ws.ID, res.Order.ID); err != nil || rec.UnbilledCents != 10000 || rec.BilledCents != 0 {
		t.Fatalf("the order = %+v, %v", rec, err)
	}
	// The same form with the right number finishes it and receives nothing.
	in.InvoiceRef = "INV-8"
	if res, err = f.buy(in); err != nil || !res.Paid || res.Repeated {
		t.Fatalf("with the right number = %+v, %v", res, err)
	}
	f.has(t, f.buns, 45, 100)

	// Billed by hand instead: the form never adds a second bill, not even
	// one said to be ahead of the delivery.
	in = f.purchase(poKey("third"), "INV-7")
	if res, err = f.buy(in); !errors.Is(err, ErrSupplierInvoiceUsed) {
		t.Fatalf("third = %+v, %v", res, err)
	}
	if _, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, res.Order.ID, POBillInput{Cents: 10000, InvoiceRef: "INV-9", Key: poKey("by-hand-bill")}, f.actor); err != nil {
		t.Fatal(err)
	}
	in.InvoiceRef, in.AcceptAhead, in.AheadReason = "INV-10", true, "delivery"
	if res, err = f.buy(in); !errors.Is(err, ErrPurchaseBilled) || res.Failed != PurchaseStepBill {
		t.Errorf("after a bill by hand = %+v, %v", res, err)
	}
	if n := f.count(t, `SELECT count(*) FROM purchase_order_bills WHERE workspace_id = $1`, f.ws.ID); n != 3 {
		t.Errorf("%d bills, want 3", n)
	}

	// Closed books: received, not billed; billed from the same form later.
	lock := NewBooksLock(f.repos)
	today, err := businessDay(ctx, f.pool, f.ws.ID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	in = f.purchase(poKey("closed"), "INV-11")
	in.Now = today.AddDate(0, 0, -40).Add(12 * time.Hour)
	if err := lock.Close(ctx, f.ws.ID, f.actor.ID, today.AddDate(0, 0, -30)); err != nil {
		t.Fatal(err)
	}
	if res, err = f.buy(in); !errors.Is(err, ErrBillPeriodClosed) || res.Failed != PurchaseStepBill || !res.Received {
		t.Fatalf("closed books = %+v, %v", res, err)
	}
	in.Now = time.Time{}
	if res, err = f.buy(in); err != nil || res.Bill == nil {
		t.Fatalf("on an open day = %+v, %v", res, err)
	}
	f.has(t, f.buns, 85, 100)
	f.checkBooksBalance(t, f.ws, "after the refusals")
}

func TestPurchaseInOneStepPaymentRefused(t *testing.T) {
	f := newBuyFixture(t, "buypayrefused")
	in := f.purchase(poKey("pay"), "INV-1")
	if _, err := f.buy(in); err != nil {
		t.Fatal(err)
	}
	// Part of it was paid on the order page in the meantime.
	ctx := context.Background()
	o, err := PurchaseByKey(ctx, f.pool, f.ws.ID, in.Key)
	if err != nil {
		t.Fatal(err)
	}
	bills, err := OrderBills(ctx, f.pool, f.ws.ID, o.ID)
	if err != nil || len(bills) != 1 {
		t.Fatalf("%d bills, %v", len(bills), err)
	}
	if _, err := PaySupplierBill(ctx, f.pool, f.ws.ID, o.ID, SupplierPayInput{BillID: bills[0].ID, Cents: 4000, AccountID: f.cash(t), Key: poKey("by-hand-pay")}, f.actor); err != nil {
		t.Fatal(err)
	}
	in.PayAccountID = f.cash(t)
	res, err := f.buy(in)
	if !errors.Is(err, ErrPayMoreThanOwed) || res.Failed != PurchaseStepPay || !res.Received || res.Bill == nil {
		t.Fatalf("paying again = %+v, %v", res, err)
	}
	if b := f.owed(t); b.OwedCents != 6000 {
		t.Errorf("owed = %+v", b)
	}
}

// Everything that can be checked first is, and then nothing is recorded.
func TestPurchaseInOneStepChecksFirst(t *testing.T) {
	f := newBuyFixture(t, "buychecks")
	ctx := context.Background()
	other := domain.User{ID: f.other.CreatedBy}
	theirs, err := CreateSupplier(ctx, f.pool, f.other.ID, SupplierInput{Name: "Their Supplier"}, other)
	if err != nil {
		t.Fatal(err)
	}
	theirProduct := f.product(t, f.other, "THEIRS", 5, 2)
	theirAccounts, err := PayAccounts(ctx, f.pool, f.other.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.cash(t)
	before, theirBefore := f.records(t, f.ws.ID), f.records(t, f.other.ID)
	tax := int64(500)
	for name, tc := range map[string]struct {
		change func(*DirectPurchaseInput)
		want   error
	}{
		"another business's supplier": {func(d *DirectPurchaseInput) { d.SupplierID = theirs.ID }, ErrNotFound},
		"another business's product":  {func(d *DirectPurchaseInput) { d.Lines[2].ProductID = theirProduct.ID }, ErrPOProduct},
		"another business's account":  {func(d *DirectPurchaseInput) { d.PayAccountID = theirAccounts[0].ID }, ErrPayAccount},
		"a new supplier and another business's product": {func(d *DirectPurchaseInput) {
			d.SupplierID, d.SupplierName, d.Lines[0].ProductID = 0, "Never Added", theirProduct.ID
		}, ErrPOProduct},
		"no supplier":             {func(d *DirectPurchaseInput) { d.SupplierID = 0 }, ErrSupplierName},
		"no lines":                {func(d *DirectPurchaseInput) { d.Lines = nil }, ErrPOLines},
		"a product twice":         {func(d *DirectPurchaseInput) { d.Lines[1] = d.Lines[0] }, ErrPOLines},
		"a sum out of range":      {func(d *DirectPurchaseInput) { d.Lines[0].Units, d.Lines[0].UnitCostCents = 1_000_000, maxCents }, ErrPOLines},
		"no total":                {func(d *DirectPurchaseInput) { d.BillCents = 0 }, ErrBillAmount},
		"a bill above the goods":  {func(d *DirectPurchaseInput) { d.BillCents = 10500 }, ErrBillExceedsReceived},
		"above, and no reason":    {func(d *DirectPurchaseInput) { d.BillCents, d.AcceptAhead = 10500, true }, ErrBillAheadReason},
		"tax nobody asked for":    {func(d *DirectPurchaseInput) { d.TaxCents = &tax }, ErrBillTaxChanged},
		"another tax treatment":   {func(d *DirectPurchaseInput) { d.TaxTreatment = domain.PurchaseTaxInCost }, ErrBillTaxChanged},
		"a key that is too long":  {func(d *DirectPurchaseInput) { d.Key = "0123456789012345678901234567890123" }, ErrPOKey},
		"a key that is too short": {func(d *DirectPurchaseInput) { d.Key = "short" }, ErrPOKey},
	} {
		in := f.purchase(poKey("check"), "INV-1")
		tc.change(&in)
		if res, err := f.buy(in); !errors.Is(err, tc.want) || res.Failed != "" || res.Order.ID != 0 {
			t.Errorf("%s: %+v, %v, want %v", name, res, err, tc.want)
		}
	}
	member := f.member(t, "clerk-"+poKey("m")+"@example.test")
	for who, by := range map[string]domain.User{"a member": member, "the other business's owner": other} {
		if _, err := RecordPurchase(ctx, f.pool, f.ws.ID, f.purchase(poKey("who"), ""), by); !errors.Is(err, ErrNotManager) {
			t.Errorf("%s: %v", who, err)
		}
	}
	if got := f.records(t, f.ws.ID); got != before {
		t.Errorf("recorded %s, want %s", got, before)
	}
	if got := f.records(t, f.other.ID); got != theirBefore {
		t.Errorf("the other business: %s, want %s", got, theirBefore)
	}
}

// A bill is rarely the exact sum of its lines.
func TestPurchaseInOneStepOtherTotals(t *testing.T) {
	f := newBuyFixture(t, "buytotals")
	ctx := context.Background()
	// Less than the lines: the order shows the rest as not billed.
	in := f.purchase(poKey("less"), "L-1")
	in.BillCents = 9900
	res, err := f.buy(in)
	if err != nil {
		t.Fatal(err)
	}
	if rec, err := ReconcilePurchaseOrder(ctx, f.pool, f.ws.ID, res.Order.ID); err != nil || rec.UnbilledCents != 100 {
		t.Errorf("a smaller bill: %+v, %v", rec, err)
	}
	// More, with a reason: recorded whole, the excess marked as ahead.
	in = f.purchase(poKey("more"), "M-1")
	in.BillCents, in.AcceptAhead, in.AheadReason = 10500, true, "delivery charge"
	if res, err = f.buy(in); err != nil || res.Bill.AheadCents != 500 {
		t.Fatalf("a bill with a delivery charge = %+v, %v", res, err)
	}
	if inv := f.ledgerNet(t, f.ws.ID, "1160"); inv != 9900+10500 {
		t.Errorf("inventory %d", inv)
	}
	// Tax claimed back is not compared with the goods and never cost.
	if _, err := f.pool.Exec(ctx, `INSERT INTO business_finance_settings (workspace_id, purchase_tax) VALUES ($1, 'recoverable')
		ON CONFLICT (workspace_id) DO UPDATE SET purchase_tax = 'recoverable'`, f.ws.ID); err != nil {
		t.Fatal(err)
	}
	tax := int64(1300)
	in = f.purchase(poKey("tax"), "T-1")
	in.BillCents, in.TaxCents, in.TaxTreatment, in.PayAccountID = 11300, &tax, domain.PurchaseTaxRecoverable, f.cash(t)
	if res, err = f.buy(in); err != nil || res.Bill.AheadCents != 0 || !res.Paid {
		t.Fatalf("a bill with tax claimed back = %+v, %v", res, err)
	}
	if got := f.ledgerNet(t, f.ws.ID, accounting.CodeRecoverableTax); got != 1300 {
		t.Errorf("recoverable tax %d", got)
	}
	if inv := f.ledgerNet(t, f.ws.ID, "1160"); inv != 9900+10500+10000 {
		t.Errorf("inventory with tax %d", inv)
	}
	f.checkBooksBalance(t, f.ws, "after the totals")
}

// Buying a product nobody has counted makes its stock exactly what arrived:
// it stops being "not counted yet" and reads as known, though anything that
// was already on the shelf is not in it. The check screen says so. A count
// afterwards puts it right.
func TestPurchaseOfAProductNobodyCounted(t *testing.T) {
	f := newBuyFixture(t, "buyuncounted")
	ctx := context.Background()
	p := f.poProduct(t, "JERKY", 0, 0, 9)
	products := NewProductRepository(f.repos)
	read := func() domain.Product {
		t.Helper()
		got, err := products.Get(ctx, f.ws.ID, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if !read().NotCounted {
		t.Fatal("the new product should not be counted yet")
	}
	in := f.purchase(poKey("jerky"), "J-1")
	in.Lines, in.BillCents = []POLineInput{{ProductID: p.ID, Units: 24, UnitCostCents: 250}}, 6000
	res, err := f.buy(in)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(); got.NotCounted || got.StockQuantity != 24 || got.Cost != 2.5 {
		t.Errorf("after: not counted %v, stock %d, cost %.2f; want false, 24 and 2.50", got.NotCounted, got.StockQuantity, got.Cost)
	}
	f.agree(t, p, res.Order, "after buying it")
	// Six were on the shelf all along: counting finds 30.
	c, err := CreateStockCount(ctx, f.pool, f.ws.ID, map[int]int{p.ID: 30}, "", "", -1, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	if err := PostStockCount(ctx, f.pool, f.ws.ID, c, nil, f.actor); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.StockQuantity != 30 {
		t.Errorf("after counting: %d", got.StockQuantity)
	}
	f.agree(t, p, res.Order, "after counting it")
}

func TestPurchaseSupplierByName(t *testing.T) {
	f := newBuyFixture(t, "buyname")
	ctx := context.Background()
	in := f.purchase(poKey("new"), "N-1")
	in.SupplierID, in.SupplierName = 0, "  Hill   Bakery "
	res, err := f.buy(in)
	if err != nil || res.Order.SupplierName != "Hill Bakery" {
		t.Fatalf("a new supplier = %+v, %v", res, err)
	}
	in = f.purchase(poKey("same"), "N-2")
	in.SupplierID, in.SupplierName = 0, "hill bakery"
	if again, err := f.buy(in); err != nil || again.Order.SupplierID != res.Order.SupplierID {
		t.Fatalf("the same name = %+v, %v", again, err)
	}
	if id, _, err := OrderWithInvoice(ctx, f.pool, f.ws.ID, res.Order.SupplierID, "n-1"); err != nil || id != res.Order.ID {
		t.Errorf("order with invoice N-1 = %d, %v", id, err)
	}
	if id, _, err := OrderWithInvoice(ctx, f.pool, f.other.ID, res.Order.SupplierID, "n-1"); err != nil || id != 0 {
		t.Errorf("another business finds the invoice: %d, %v", id, err)
	}
}

func TestPurchaseProductsNamed(t *testing.T) {
	f := newBuyFixture(t, "buywords")
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE products SET name = 'House coffee' WHERE id = $1`, f.coffee.ID)
	exec(`UPDATE products SET name = 'Buns' WHERE id = $1`, f.buns.ID)
	twin := f.poProduct(t, "TWIN", 1, 0, 1)
	exec(`UPDATE products SET name = 'House  Coffee' WHERE id = $1`, twin.ID)
	exec(`INSERT INTO product_codes (workspace_id, product_id, kind, code) VALUES ($1, $2, 'barcode', '0012345')`, f.ws.ID, f.oil.ID)
	var pack int
	if err := f.pool.QueryRow(ctx, `INSERT INTO product_packs (workspace_id, product_id, name, units, price) VALUES ($1, $2, 'Case', 12, 20) RETURNING id`, f.ws.ID, f.oil.ID).Scan(&pack); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO product_codes (workspace_id, product_id, pack_id, kind, code) VALUES ($1, $2, $3, 'barcode', '9912345')`, f.ws.ID, f.oil.ID, pack)
	for text, want := range map[string][]int{
		"house coffee (COFFEE)": {f.coffee.ID}, "coffee": {f.coffee.ID}, " buns ": {f.buns.ID}, "0012345": {f.oil.ID},
		"HOUSE COFFEE": {f.coffee.ID, twin.ID}, "9912345": nil, "house": nil, "": nil,
	} {
		if got, err := PurchaseProductsNamed(ctx, f.pool, f.ws.ID, text); err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%q = %v, %v, want %v", text, got, err, want)
		}
	}
	if got, err := PurchaseProductsNamed(ctx, f.pool, f.other.ID, "COFFEE"); err != nil || len(got) != 0 {
		t.Errorf("another business finds %v, %v", got, err)
	}
	exec(`UPDATE products SET status = 'archived' WHERE id = $1`, f.buns.ID)
	if got, err := PurchaseProductsNamed(ctx, f.pool, f.ws.ID, "buns"); err != nil || len(got) != 0 {
		t.Errorf("an archived product: %v, %v", got, err)
	}
}
