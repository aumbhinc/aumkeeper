package repository

// Fulfilling a pay-later order issues its invoice (#1662), against a real
// database. The issue's example: 10 bought at $4.00, 3 sold at $10.00 to
// be paid later and marked fulfilled with no invoice. Before the fix the
// books showed no sale, no cost and nothing owed until someone pressed
// Create invoice.

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

type payLaterOrders struct {
	poFixture
	invoices InvoiceRepository
	item     domain.Product // sells for $10.00
	suffix   string
}

// newPayLaterOrders buys 10 of an item at $4.00 on a purchase order and
// records the supplier's bill, so the books hold $40.00 of inventory.
func newPayLaterOrders(t *testing.T, tag string) *payLaterOrders {
	t.Helper()
	f := newPOFixture(t, tag)
	ctx := context.Background()
	for _, ws := range []int{f.ws.ID, f.other.ID} {
		if err := setTestRate(ctx, f.orders, ws, 0); err != nil {
			t.Fatal(err)
		}
	}
	// Orders and the invoice a fulfilment issues are dated the business's today.
	day, err := businessDay(ctx, f.pool, f.ws.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.day = day
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	item, err := NewProductRepository(f.repos).Create(ctx, domain.Product{WorkspaceID: f.ws.ID, SKU: "LATER-" + suffix,
		Name: "Tea tin", Unit: "each", Price: 10, Status: domain.ProductStatusActive}, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	po := f.order(t, item, 10, 400)
	if _, err := f.receive(po, 10, poKey("later-recv"), f.actor); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordSupplierBill(ctx, f.pool, f.ws.ID, po.ID, POBillInput{Cents: 4000, InvoiceRef: "BILL-" + suffix, On: day, Key: poKey("later-bill")}, f.actor); err != nil {
		t.Fatal(err)
	}
	p := &payLaterOrders{poFixture: f, invoices: NewInvoiceRepository(f.repos), item: item, suffix: suffix}
	p.books(t, sales{inventory: 4000}, "10 bought at $4.00")
	return p
}

// sales is what the books hold for the item's sales, in cents.
type sales struct{ inventory, cost, revenue, owed int64 }

func (f *payLaterOrders) books(t *testing.T, want sales, when string) {
	t.Helper()
	got := sales{f.codeBalance(t, f.ws.ID, "1160"), f.codeBalance(t, f.ws.ID, "5100"),
		f.codeBalance(t, f.ws.ID, "4090"), f.codeBalance(t, f.ws.ID, "1150")}
	if got != want {
		t.Errorf("%s: inventory (1160) %d, cost of goods (5100) %d, revenue (4090) %d, owed (1150) %d cents; want %d, %d, %d, %d",
			when, got.inventory, got.cost, got.revenue, got.owed, want.inventory, want.cost, want.revenue, want.owed)
	}
	f.booksBalanceAsOf(t, f.ws, f.day.AddDate(0, 0, 1), when)
}

// payLater places an open order for qty of the item at a discount.
func (f *payLaterOrders) payLater(t *testing.T, qty int, percent float64) domain.Order {
	t.Helper()
	o, err := f.orders.Create(context.Background(), domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor,
		Status: domain.OrderStatusOpen, WalkIn: true, OrderDiscount: domain.Discount{Percent: percent},
		Items: []domain.OrderItem{{ProductID: f.item.ID, Quantity: qty}}})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func (f *payLaterOrders) stock(t *testing.T) int {
	t.Helper()
	return f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, f.item.ID)
}

func (f *payLaterOrders) invoiceOf(t *testing.T, orderID int) domain.Invoice {
	t.Helper()
	var inv domain.Invoice
	var paidOn *time.Time
	if err := f.pool.QueryRow(context.Background(), `SELECT id, number, status, amount::float8, amount_paid::float8, issue_date, due_date, paid_on
		FROM invoices WHERE workspace_id = $1 AND order_id = $2`, f.ws.ID, orderID).Scan(
		&inv.ID, &inv.Number, &inv.Status, &inv.Amount, &inv.AmountPaid, &inv.IssueDate, &inv.DueDate, &paidOn); err != nil {
		t.Fatalf("order %d has no invoice: %v", orderID, err)
	}
	if paidOn != nil {
		inv.PaidOn = *paidOn
	}
	return inv
}

func (f *payLaterOrders) checksClean(t *testing.T, when string) {
	t.Helper()
	found, err := InventoryDiscrepancies(context.Background(), f.pool, f.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Errorf("%s: inventory check lists %+v, want nothing", when, found)
	}
}

// The issue's steps and figures.
func TestFulfilledPayLaterOrderReachesTheBooks(t *testing.T) {
	f := newPayLaterOrders(t, "pay-later")
	ctx := context.Background()
	otherJournals := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, f.other.ID)

	o := f.payLater(t, 3, 0)
	if o.Total != 30 || f.stock(t) != 7 {
		t.Fatalf("order total %v, stock %d; want 30 and 7", o.Total, f.stock(t))
	}
	f.books(t, sales{inventory: 4000}, "order placed")

	// Another business can't fulfil it, and issues nothing.
	if err := f.orders.SetStatus(ctx, f.other.ID, o.ID, domain.OrderStatusFulfilled); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another business fulfilling: %v, want ErrNotFound", err)
	}

	if err := f.orders.SetStatus(ctx, f.ws.ID, o.ID, domain.OrderStatusFulfilled); err != nil {
		t.Fatal(err)
	}
	sold := sales{inventory: 2800, cost: 1200, revenue: 3000, owed: 3000}
	f.books(t, sold, "fulfilled without an invoice")
	inv := f.invoiceOf(t, o.ID)
	if inv.Status != domain.InvoiceStatusUnpaid || inv.Amount != 30 || inv.AmountPaid != 0 ||
		!inv.IssueDate.Equal(f.day) || !inv.DueDate.Equal(f.day.AddDate(0, 0, InvoiceTermsDays)) {
		t.Errorf("invoice: %+v; want unpaid, $30.00 owed, issued %v, due in %d days", inv, f.day, InvoiceTermsDays)
	}
	for _, source := range []string{invoiceIssueSource(inv.ID), invoiceCostSource(inv.ID)} {
		if d := f.journalDate(t, f.ws.ID, source); !d.Equal(f.day) {
			t.Errorf("%s dated %v, want the day it was fulfilled, %v", source, d, f.day)
		}
	}
	if f.stock(t) != 7 {
		t.Errorf("fulfilling moved stock: %d, want 7", f.stock(t))
	}
	f.checksClean(t, "fulfilled")

	// Again, a cancel afterwards and Create invoice: refused, nothing more.
	if err := f.orders.SetStatus(ctx, f.ws.ID, o.ID, domain.OrderStatusFulfilled); !errors.Is(err, ErrStatusChange) {
		t.Errorf("fulfilling again: %v, want ErrStatusChange", err)
	}
	if err := f.orders.SetStatus(ctx, f.ws.ID, o.ID, domain.OrderStatusCancelled); !errors.Is(err, ErrStatusChange) {
		t.Errorf("cancelling a fulfilled order: %v, want ErrStatusChange", err)
	}
	if _, err := f.invoices.Create(ctx, f.ws.ID, o.ID, f.day, f.day); !errors.Is(err, ErrDuplicate) {
		t.Errorf("Create invoice afterwards: %v, want ErrDuplicate", err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM invoices WHERE order_id = $1`, o.ID); n != 1 {
		t.Errorf("%d invoices, want 1", n)
	}
	f.books(t, sold, "repeats refused")

	// The customer pays: the receivable clears.
	if _, err := f.invoices.AddPayment(ctx, f.ws.ID, inv.ID, domain.InvoicePayment{PaidOn: f.day, Amount: 30, Method: domain.PayCard,
		RequestKey: "later-pay-" + f.suffix}, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	f.books(t, sales{inventory: 2800, cost: 1200, revenue: 3000}, "paid")

	// One comes back to the shelf: its cost goes back to inventory once.
	got, err := f.orders.Get(ctx, f.ws.ID, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := domain.SaleReversal{Token: "later-refund-" + f.suffix, Kind: domain.SaleRefund, Date: f.day, Reason: "Brought back", Quote: true,
		Items: map[int]domain.ReturnItem{got.Items[0].ID: {Quantity: 1, Restock: true}}}
	q, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, f.actor, r)
	if err != nil {
		t.Fatalf("refund quote: %v", err)
	}
	r.Quote, r.Confirmation = false, q.Confirmation
	for range 2 {
		if _, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, f.actor, r); err != nil {
			t.Fatalf("refund: %v", err)
		}
	}
	if inv, cost := f.codeBalance(t, f.ws.ID, "1160"), f.codeBalance(t, f.ws.ID, "5100"); inv != 3200 || cost != 800 {
		t.Errorf("after one restocked: inventory %d, cost of goods %d; want 3200, 800", inv, cost)
	}
	if f.stock(t) != 8 {
		t.Errorf("stock after the refund %d, want 8", f.stock(t))
	}
	f.booksBalanceAsOf(t, f.ws, f.day.AddDate(0, 0, 1), "refund")
	f.checksClean(t, "refund")

	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, f.other.ID); n != otherJournals {
		t.Errorf("another business's books changed: %d journals, was %d", n, otherJournals)
	}
}

// An order invoiced before it is fulfilled keeps its invoice and posts
// nothing more; one whose invoice was voided first gets no second one and is
// not fulfilled, so no sale is confirmed that the books lack; one given away free gets a settled $0.00
// invoice that records only the goods' cost (#1656).
func TestFulfilOrderInvoicesOnlyWhenNoneWasIssued(t *testing.T) {
	f := newPayLaterOrders(t, "pay-later-kinds")
	ctx := context.Background()

	billed := f.payLater(t, 1, 0)
	if _, err := f.invoices.Create(ctx, f.ws.ID, billed.ID, f.day, f.day.AddDate(0, 0, 30)); err != nil {
		t.Fatal(err)
	}
	invoiced := sales{inventory: 3600, cost: 400, revenue: 1000, owed: 1000}
	f.books(t, invoiced, "invoiced before fulfilling")
	if err := f.orders.SetStatus(ctx, f.ws.ID, billed.ID, domain.OrderStatusFulfilled); err != nil {
		t.Fatal(err)
	}
	f.books(t, invoiced, "fulfilled after its invoice")

	voided := f.payLater(t, 1, 0)
	inv, err := f.invoices.Create(ctx, f.ws.ID, voided.ID, f.day, f.day)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.invoices.SetStatus(ctx, f.ws.ID, inv.ID, domain.InvoiceStatusVoid, f.day); err != nil {
		t.Fatal(err)
	}
	f.books(t, invoiced, "second order's invoice voided")
	// It can't have a second invoice, so it is not fulfilled: the goods
	// would leave with no sale in the books. Nothing changes, however
	// often it is tried.
	for try := 0; try < 2; try++ {
		if err := f.orders.SetStatus(ctx, f.ws.ID, voided.ID, domain.OrderStatusFulfilled); !errors.Is(err, ErrOrderInvoiceVoided) {
			t.Fatalf("fulfilling after its invoice was voided (try %d): %v, want ErrOrderInvoiceVoided", try+1, err)
		}
		f.books(t, invoiced, "fulfil refused after its invoice was voided")
		if got, err := f.orders.Get(ctx, f.ws.ID, voided.ID); err != nil || got.Status != domain.OrderStatusOpen {
			t.Fatalf("voided order after a refused fulfil: %q, %v; want open", got.Status, err)
		}
		if n := f.count(t, `SELECT COUNT(*) FROM invoices WHERE order_id = $1`, voided.ID); n != 1 {
			t.Errorf("%d invoices for the voided order, want 1", n)
		}
	}
	// The way out the page gives: cancel it, and its stock comes back.
	if err := f.orders.SetStatus(ctx, f.ws.ID, voided.ID, domain.OrderStatusCancelled); err != nil {
		t.Fatalf("cancelling the voided order: %v", err)
	}
	f.books(t, invoiced, "voided order cancelled")

	free := f.payLater(t, 2, 100)
	if err := f.orders.SetStatus(ctx, f.ws.ID, free.ID, domain.OrderStatusFulfilled); err != nil {
		t.Fatal(err)
	}
	// Units left: 10 - 1 - 2 = 7, the cancelled order's unit back in stock.
	f.books(t, sales{inventory: 2800, cost: 1200, revenue: 1000, owed: 1000}, "free order fulfilled")
	settled := f.invoiceOf(t, free.ID)
	if settled.Status != domain.InvoiceStatusPaid || settled.Amount != 0 || !settled.PaidOn.Equal(f.day) {
		t.Errorf("free order's invoice: %+v; want $0.00, paid on %v", settled, f.day)
	}
	if n := f.journalsFor(t, f.ws.ID, invoiceIssueSource(settled.ID)); n != 0 {
		t.Errorf("a $0.00 invoice posted %d revenue journals, want 0", n)
	}
	var overdue int
	if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM invoices WHERE workspace_id = $1 AND status = 'unpaid' AND amount = 0`, f.ws.ID).Scan(&overdue); err != nil || overdue != 0 {
		t.Errorf("%d unpaid $0.00 invoices (%v), want none to chase", overdue, err)
	}
	f.checksClean(t, "three kinds fulfilled")
}

// Two fulfils at once issue one invoice and post one sale; with the books
// closed for today nothing changes and the order stays open.
func TestFulfilOrderRaceAndClosedBooks(t *testing.T) {
	f := newPayLaterOrders(t, "pay-later-race")
	ctx := context.Background()

	o := f.payLater(t, 3, 0)
	errs := raceSame(dupAttempts, func(int) error {
		return f.orders.SetStatus(ctx, f.ws.ID, o.ID, domain.OrderStatusFulfilled)
	})
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, ErrStatusChange):
			t.Errorf("racing fulfil: %v", err)
		}
	}
	if ok != 1 {
		t.Errorf("%d racing fulfils succeeded, want 1", ok)
	}
	f.books(t, sales{inventory: 2800, cost: 1200, revenue: 3000, owed: 3000}, "racing fulfils")

	closed := f.payLater(t, 1, 0)
	if err := NewBooksLock(f.repos).Close(ctx, f.ws.ID, f.actor.ID, f.day); err != nil {
		t.Fatal(err)
	}
	if err := f.orders.SetStatus(ctx, f.ws.ID, closed.ID, domain.OrderStatusFulfilled); !errors.Is(err, ErrPeriodClosed) {
		t.Fatalf("fulfilling with the books closed: %v, want ErrPeriodClosed", err)
	}
	got, err := f.orders.Get(ctx, f.ws.ID, closed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.OrderStatusOpen || f.count(t, `SELECT COUNT(*) FROM invoices WHERE order_id = $1`, closed.ID) != 0 {
		t.Errorf("closed books: order %s with an invoice; want it open with none", got.Status)
	}
	f.books(t, sales{inventory: 2800, cost: 1200, revenue: 3000, owed: 3000}, "refused in a closed period")
}

// A pay-later dish made to order (#1158): fulfilling it issues its invoice
// and posts the sale and what is owed, but no cost of goods, since the
// dish's cost is the owner's estimate and it keeps no stock.
func TestFulfilledPayLaterDishPostsNoCost(t *testing.T) {
	f := newPayLaterOrders(t, "pay-later-dish")
	ctx := context.Background()
	dish, err := NewProductRepository(f.repos).Create(ctx, domain.Product{WorkspaceID: f.ws.ID, SKU: "DISH-" + f.suffix,
		Name: "Curry", Unit: "each", Price: 10, Cost: 3, Status: domain.ProductStatusActive, MadeToOrder: true}, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	f.item = dish
	o := f.payLater(t, 2, 0)
	if n := f.count(t, `SELECT COUNT(*) FROM order_items WHERE order_id = $1 AND unit_cost_snapshot > 0 AND NOT stock_tracked`, o.ID); n != 1 {
		t.Fatalf("the dish line has no estimate on it (%d lines), so this test proves nothing", n)
	}
	if err := f.orders.SetStatus(ctx, f.ws.ID, o.ID, domain.OrderStatusFulfilled); err != nil {
		t.Fatal(err)
	}
	if inv := f.invoiceOf(t, o.ID); inv.Amount != 20 {
		t.Errorf("invoice for %v, want 20", inv.Amount)
	}
	f.books(t, sales{inventory: 4000, revenue: 2000, owed: 2000}, "pay-later dish fulfilled")
	f.checksClean(t, "pay-later dish fulfilled")
}
