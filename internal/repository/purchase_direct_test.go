package repository

// #1733: a purchase recorded in one step, on a real database: a made-up
// 24-hour gas station with a kitchen, and a second business that must not
// reach any of it.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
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

// closeBooks closes the books through 30 days ago and returns a clock before
// that, on which a delivery can be received but not billed.
func (f buyFixture) closeBooks(t *testing.T) time.Time {
	t.Helper()
	ctx := context.Background()
	today, err := businessDay(ctx, f.pool, f.ws.ID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if err := NewBooksLock(f.repos).Close(ctx, f.ws.ID, f.actor.ID, today.AddDate(0, 0, -30)); err != nil {
		t.Fatal(err)
	}
	return today.AddDate(0, 0, -40).Add(12 * time.Hour)
}

func TestPurchaseInOneStepBillRefused(t *testing.T) {
	f := newBuyFixture(t, "buyrefused")
	ctx := context.Background()
	closed := f.closeBooks(t)

	// Closed books: received, neither billed nor paid.
	in := f.purchase(poKey("closed"), "INV-1")
	in.PayAccountID, in.Now = f.cash(t), closed
	res, err := f.buy(in)
	if !errors.Is(err, ErrBillPeriodClosed) || res.Failed != PurchaseStepBill || !res.Received || res.Bill != nil || res.Paid {
		t.Fatalf("closed books = %+v, %v", res, err)
	}
	f.has(t, f.buns, 25, 100)
	if rec, err := ReconcilePurchaseOrder(ctx, f.pool, f.ws.ID, res.Order.ID); err != nil || rec.UnbilledCents != 10000 || rec.BilledCents != 0 {
		t.Fatalf("the order = %+v, %v", rec, err)
	}
	// The same form on an open day finishes it and receives nothing.
	in.Now = time.Time{}
	if res, err = f.buy(in); err != nil || !res.Paid || res.Repeated {
		t.Fatalf("on an open day = %+v, %v", res, err)
	}
	f.has(t, f.buns, 25, 100)

	// Billed by hand instead: the form never adds a second bill, not even
	// one said to be ahead of the delivery.
	in = f.purchase(poKey("by-hand"), "INV-2")
	in.Now = closed
	if res, err = f.buy(in); !errors.Is(err, ErrBillPeriodClosed) {
		t.Fatalf("closed books again = %+v, %v", res, err)
	}
	if _, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, res.Order.ID, POBillInput{Cents: 5000, InvoiceRef: "INV-2", Key: poKey("by-hand-bill")}, f.actor); err != nil {
		t.Fatal(err)
	}
	in.Now, in.InvoiceRef, in.AcceptAhead, in.AheadReason = time.Time{}, "INV-3", true, "delivery"
	if res, err = f.buy(in); !errors.Is(err, ErrPurchaseBilled) || res.Failed != PurchaseStepBill {
		t.Errorf("after a bill by hand = %+v, %v", res, err)
	}
	if n := f.count(t, `SELECT count(*) FROM purchase_order_bills WHERE workspace_id = $1`, f.ws.ID); n != 2 {
		t.Errorf("%d bills, want 2", n)
	}
	f.checkBooksBalance(t, f.ws, "after the refusals")
}

// The order page's own bill form and the purchase form sent again, at the
// same moment: one bill, whichever comes first.
func TestPurchaseBilledByHandAtOnce(t *testing.T) {
	f := newBuyFixture(t, "buyhandrace")
	ctx := context.Background()
	closed := f.closeBooks(t)
	cash := f.cash(t)
	byHand := 0
	for i := range 40 {
		in := f.purchase(poKey("race"), fmt.Sprintf("INV-%d", i))
		in.Now = closed
		first, err := f.buy(in)
		if !errors.Is(err, ErrBillPeriodClosed) {
			t.Fatalf("round %d: %v", i, err)
		}
		in.Now, in.BillCents, in.AcceptAhead, in.AheadReason, in.PayAccountID = time.Time{}, 10500, true, "delivery", cash
		var handErr, formErr error
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Go(func() {
			<-start
			_, handErr = RecordSupplierBill(ctx, f.pool, f.ws.ID, first.Order.ID, POBillInput{Cents: 10000, InvoiceRef: fmt.Sprintf("HAND-%d", i), Key: poKey("hand-bill")}, f.actor)
		})
		wg.Go(func() {
			<-start
			_, formErr = f.buy(in)
		})
		close(start)
		wg.Wait()
		var bills int
		var billed int64
		if err := f.pool.QueryRow(ctx, `SELECT count(*), COALESCE(SUM(cents), 0)::bigint FROM purchase_order_bills WHERE workspace_id = $1 AND po_id = $2`, f.ws.ID, first.Order.ID).Scan(&bills, &billed); err != nil {
			t.Fatal(err)
		}
		switch {
		case bills != 1:
			t.Fatalf("round %d: %d bills for %d cents (by hand %v, form %v)", i, bills, billed, handErr, formErr)
		case handErr == nil && billed == 10000 && errors.Is(formErr, ErrPurchaseBilled):
			byHand++
		case formErr == nil && billed == 10500 && errors.Is(handErr, ErrBillExceedsReceived):
		default:
			t.Fatalf("round %d: billed %d, by hand %v, form %v", i, billed, handErr, formErr)
		}
	}
	// Owed is one bill for each order billed by hand; the form's were paid.
	if b := f.owed(t); b.OwedCents != int64(byHand)*10000 {
		t.Errorf("owed %d after %d bills by hand", b.OwedCents, byHand)
	}
	t.Logf("%d of 40 went to the bill by hand", byHand)
	f.checkBooksBalance(t, f.ws, "after the rounds")
}

// A number this supplier already used is refused before anything arrives:
// nothing can take a received delivery back out.
func TestPurchaseWithAUsedInvoiceNumber(t *testing.T) {
	f := newBuyFixture(t, "buyused")
	ctx := context.Background()
	first := f.purchase(poKey("first"), "INV-7")
	bought, err := f.buy(first)
	if err != nil {
		t.Fatal(err)
	}
	refused := func(what string, in DirectPurchaseInput) {
		t.Helper()
		before := f.records(t, f.ws.ID)
		if res, err := f.buy(in); !errors.Is(err, ErrSupplierInvoiceUsed) || res.Failed != "" || res.Order.ID != 0 {
			t.Errorf("%s = %+v, %v", what, res, err)
		}
		if got := f.records(t, f.ws.ID); got != before {
			t.Errorf("%s recorded %s, was %s", what, got, before)
		}
	}
	refused("the same number", f.purchase(poKey("second"), " inv-7 "))
	byName := f.purchase(poKey("by-name"), "INV-7")
	byName.SupplierID, byName.SupplierName = 0, "acme  wholesale"
	refused("the same number, the supplier typed", byName)
	f.has(t, f.buns, 25, 100)
	// The first form again, its answer lost, still finishes.
	first.PayAccountID = f.cash(t)
	if res, err := f.buy(first); err != nil || !res.Paid || res.Order.ID != bought.Order.ID {
		t.Fatalf("the first form again = %+v, %v", res, err)
	}

	// An earlier delivery with the number that was never billed counts too,
	// until it is billed under another number.
	unbilled := f.purchase(poKey("unbilled"), "INV-8")
	unbilled.Now = f.closeBooks(t)
	res, err := f.buy(unbilled)
	if !errors.Is(err, ErrBillPeriodClosed) {
		t.Fatalf("unbilled = %+v, %v", res, err)
	}
	refused("a number whose delivery is not billed", f.purchase(poKey("third"), "inv-8"))
	if u, err := InvoiceUsed(ctx, f.pool, f.ws.ID, f.supplier.ID, "inv-8", 0); err != nil || u.OrderID != res.Order.ID || !u.Unbilled || u.Label != res.Order.Label() {
		t.Errorf("inv-8 is used by %+v, %v", u, err)
	}
	if u, err := InvoiceUsed(ctx, f.pool, f.ws.ID, f.supplier.ID, "inv-8", res.Order.ID); err != nil || u.OrderID != 0 {
		t.Errorf("its own form sees %+v, %v", u, err)
	}
	unbilled.Now = time.Time{}
	if _, err := f.buy(unbilled); err != nil {
		t.Errorf("the unbilled form again: %v", err)
	}
	// Another supplier's number is another number.
	other := f.purchase(poKey("other"), "INV-7")
	other.SupplierID, other.SupplierName = 0, "Hill Bakery"
	if res, err := f.buy(other); err != nil || !res.SupplierAdded {
		t.Errorf("another supplier = %+v, %v", res, err)
	}
	f.has(t, f.buns, 65, 100)
}

// A purchase cut off after its order was made, entered again on a new form,
// and then the first form sent again: the delivery is received once.
func TestPurchaseLeftBehindThenEnteredAgain(t *testing.T) {
	f := newBuyFixture(t, "buyleft")
	ctx := context.Background()
	for i, approve := range []bool{false, true} {
		first := f.purchase(poKey("left"), fmt.Sprintf("INV-%d", i))
		left, _, err := orderPurchase(ctx, f.pool, f.ws.ID, first, f.actor)
		if err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf("Bought without an order, invoice INV-%d", i); left.Note != want {
			t.Errorf("note %q, want %q", left.Note, want)
		}
		if approve {
			if _, err := ApprovePurchaseOrder(ctx, f.pool, f.ws.ID, left.ID, f.actor); err != nil {
				t.Fatal(err)
			}
		}
		again := f.purchase(poKey("again"), first.InvoiceRef)
		again.PayAccountID = f.cash(t)
		if res, err := f.buy(again); err != nil || !res.Paid {
			t.Fatalf("entered again = %+v, %v", res, err)
		}
		before := f.records(t, f.ws.ID)
		res, err := f.buy(first)
		if !errors.Is(err, ErrSupplierInvoiceUsed) || res.Failed != PurchaseStepReceive || res.Received || res.Order.ID != left.ID {
			t.Fatalf("the first form again = %+v, %v", res, err)
		}
		if got := f.records(t, f.ws.ID); got != before {
			t.Errorf("recorded %s, was %s", got, before)
		}
		f.has(t, f.buns, 5+20*(i+1), 100)
	}
	// Left behind and not entered anywhere else, the form finishes it.
	in := f.purchase(poKey("alone"), "INV-9")
	if _, _, err := orderPurchase(ctx, f.pool, f.ws.ID, in, f.actor); err != nil {
		t.Fatal(err)
	}
	if res, err := f.buy(in); err != nil || !res.Received || res.Bill == nil {
		t.Errorf("finishing it = %+v, %v", res, err)
	}
	f.has(t, f.buns, 65, 100)
}

// The longest number is kept on the receipt whole, so it is found again.
func TestPurchaseInvoiceNumberLength(t *testing.T) {
	f := newBuyFixture(t, "buylong")
	closed := f.closeBooks(t)
	before := f.records(t, f.ws.ID)
	if _, err := f.buy(f.purchase(poKey("sixty-one"), strings.Repeat("9", 61))); !errors.Is(err, ErrPOText) || f.records(t, f.ws.ID) != before {
		t.Errorf("61 characters: %v", err)
	}
	in := f.purchase(poKey("sixty"), strings.Repeat("9", 60))
	in.Now = closed
	if res, err := f.buy(in); !errors.Is(err, ErrBillPeriodClosed) || !res.Received {
		t.Fatalf("60 characters = %+v, %v", res, err)
	}
	if _, err := f.buy(f.purchase(poKey("sixty-again"), in.InvoiceRef)); !errors.Is(err, ErrSupplierInvoiceUsed) {
		t.Errorf("60 characters again: %v", err)
	}
}

// Too few connections for a claim: refused at once, never left waiting.
func TestPurchaseOnATinyPool(t *testing.T) {
	f := newBuyFixture(t, "buytiny")
	for _, conns := range []int32{1, 2} {
		cfg := f.pool.Config()
		cfg.MinConns, cfg.MaxConns = 0, conns
		tiny, err := pgxpool.NewWithConfig(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		before, start := f.records(t, f.ws.ID), time.Now()
		var wg sync.WaitGroup
		for n := range 4 {
			in := f.purchase(poKey(fmt.Sprintf("tiny%d", n)), fmt.Sprintf("INV-%d", n))
			wg.Go(func() {
				if _, err := RecordPurchase(context.Background(), tiny, f.ws.ID, in, f.actor); !errors.Is(err, ErrPurchasePool) {
					t.Errorf("%d connections: %v", conns, err)
				}
			})
		}
		wg.Wait()
		if took := time.Since(start); took > 5*time.Second || f.records(t, f.ws.ID) != before {
			t.Errorf("%d connections: %s, %s, was %s", conns, took, f.records(t, f.ws.ID), before)
		}
		// Without a number there is nothing to claim.
		if _, err := RecordPurchase(context.Background(), tiny, f.ws.ID, f.purchase(poKey("no-number"), ""), f.actor); err != nil {
			t.Errorf("%d connections, no number: %v", conns, err)
		}
		tiny.Close()
	}
}

// Two different forms with one invoice, confirmed at the same moment.
func TestPurchaseSameInvoiceFromTwoForms(t *testing.T) {
	f := newBuyFixture(t, "buytwoforms")
	const rounds = 15
	for i := range rounds {
		var errs [2]error
		var wg sync.WaitGroup
		for n := range errs {
			in := f.purchase(poKey(fmt.Sprintf("form%d", n)), fmt.Sprintf("INV-%d", i))
			if i%3 != 0 { // the supplier typed in one of them, or new in both
				name := f.supplier.Name
				if i%3 == 2 {
					name = fmt.Sprintf("New Dairy %d", i)
				}
				if n == 1 || i%3 == 2 {
					in.SupplierID, in.SupplierName = 0, name
				}
			}
			wg.Go(func() { _, errs[n] = f.buy(in) })
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs[0], errs[1]), ErrSupplierInvoiceUsed) {
			t.Fatalf("round %d: %v and %v, want one of them refused", i, errs[0], errs[1])
		}
	}
	f.has(t, f.buns, 5+20*rounds, 100)
	if n := f.count(t, `SELECT count(*) FROM purchase_orders WHERE workspace_id = $1`, f.ws.ID); n != rounds {
		t.Errorf("%d orders, want %d", n, rounds)
	}
	if n := f.count(t, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`); n != 0 {
		t.Errorf("%d claims left behind", n)
	}
}

// Many purchases at once must not starve each other of connections.
func TestPurchasesAtOnceOnASmallPool(t *testing.T) {
	f := newBuyFixture(t, "buysmallpool")
	cfg := f.pool.Config()
	cfg.MaxConns = 3
	small, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer small.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range 12 {
		in := f.purchase(poKey(fmt.Sprintf("small%d", i)), fmt.Sprintf("INV-%d", i))
		wg.Go(func() {
			if res, err := RecordPurchase(ctx, small, f.ws.ID, in, f.actor); err != nil {
				t.Errorf("%s: %v", res.Failed, err)
			}
		})
	}
	wg.Wait()
	f.has(t, f.buns, 5+12*20, 100)
}

// Two purchases of the same products in opposite order.
func TestPurchasesInOppositeOrder(t *testing.T) {
	f := newBuyFixture(t, "buyopposite")
	const rounds = 30
	for i := range rounds {
		var wg sync.WaitGroup
		for n := range 2 {
			in := f.purchase(poKey(fmt.Sprintf("way%d", n)), "")
			if n == 1 {
				slices.Reverse(in.Lines)
			}
			wg.Go(func() {
				if res, err := f.buy(in); err != nil {
					t.Errorf("round %d: %s: %v", i, res.Failed, err)
				}
			})
		}
		wg.Wait()
	}
	f.has(t, f.buns, 5+2*20*rounds, 100)
	f.checkBooksBalance(t, f.ws, "after the rounds")
}

func TestOnceMore(t *testing.T) {
	deadlock := fmt.Errorf("lock product: %w", &pgconn.PgError{Code: "40P01"})
	other := errors.New("refused")
	for name, tc := range map[string]struct {
		errs  []error
		calls int
		want  error
	}{
		"fine": {[]error{nil}, 1, nil}, "refused": {[]error{other}, 1, other},
		"deadlock, then fine": {[]error{deadlock, nil}, 2, nil}, "deadlock twice": {[]error{deadlock, deadlock}, 2, deadlock},
	} {
		calls := 0
		_, err := onceMore(func() (int, error) { calls++; return calls, tc.errs[calls-1] })
		if calls != tc.calls || !errors.Is(err, tc.want) {
			t.Errorf("%s: %d calls, %v", name, calls, err)
		}
	}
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
	if u, err := InvoiceUsed(ctx, f.pool, f.ws.ID, res.Order.SupplierID, "n-1", 0); err != nil || u.OrderID != res.Order.ID || u.Unbilled {
		t.Errorf("order with invoice N-1 = %+v, %v", u, err)
	}
	if u, err := InvoiceUsed(ctx, f.pool, f.other.ID, res.Order.SupplierID, "n-1", 0); err != nil || u.OrderID != 0 {
		t.Errorf("another business finds the invoice: %+v, %v", u, err)
	}
	// Archived, the name is not taken for a new supplier's.
	if err := ArchiveSupplier(ctx, f.pool, f.ws.ID, res.Order.SupplierID, f.actor); err != nil {
		t.Fatal(err)
	}
	before := f.records(t, f.ws.ID)
	in = f.purchase(poKey("archived"), "N-1")
	in.SupplierID, in.SupplierName = 0, "Hill Bakery"
	if _, err := f.buy(in); !errors.Is(err, ErrSupplierArchived) || f.records(t, f.ws.ID) != before {
		t.Errorf("an archived supplier's name: %v, %s, was %s", err, f.records(t, f.ws.ID), before)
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
	pasted := f.poProduct(t, "NB-1", 1, 0, 1)
	exec(`UPDATE products SET name = $2 WHERE id = $1`, pasted.ID, "\u00a0Night\u00a0 Snack")
	exec(`INSERT INTO product_codes (workspace_id, product_id, kind, code) VALUES ($1, $2, 'barcode', '0012345')`, f.ws.ID, f.oil.ID)
	var pack int
	if err := f.pool.QueryRow(ctx, `INSERT INTO product_packs (workspace_id, product_id, name, units, price) VALUES ($1, $2, 'Case', 12, 20) RETURNING id`, f.ws.ID, f.oil.ID).Scan(&pack); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO product_codes (workspace_id, product_id, pack_id, kind, code) VALUES ($1, $2, $3, 'barcode', '9912345')`, f.ws.ID, f.oil.ID, pack)
	for text, want := range map[string][]int{
		"house coffee (COFFEE)": {f.coffee.ID}, "coffee": {f.coffee.ID}, " buns ": {f.buns.ID}, "0012345": {f.oil.ID},
		"HOUSE COFFEE": {f.coffee.ID, twin.ID}, "night snack": {pasted.ID}, "Night\u00a0 Snack (NB-1)": {pasted.ID}, "9912345": nil, "house": nil, "": nil,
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
