package repository

// Orders given away free and invoiced later (#1656), against a real
// database. The $0.00 invoice has no revenue and no receivable, but the
// goods left the shop: their cost moves from inventory (1160) to cost of
// goods (5100) once, as it does for a free counter sale, and comes back
// once when the invoice is voided or the order refunded.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"aumkeeper/internal/domain"
)

type freeOrders struct {
	posFixture
	invoices InvoiceRepository
	item     domain.Product // sells for $10.00, costs $4.00
}

func newFreeOrders(t *testing.T, tag string) freeOrders {
	t.Helper()
	f := newPOSFixture(t, tag)
	if err := f.orders.SetTaxRate(context.Background(), f.ws.ID, f.actor.ID, 0); err != nil {
		t.Fatal(err)
	}
	return freeOrders{posFixture: f, invoices: NewInvoiceRepository(f.repos), item: f.product(t, f.ws, "GIFT", 10, 4)}
}

// payLater places an open order for three items at the given discount.
func (f freeOrders) payLater(t *testing.T, percent float64) domain.Order {
	t.Helper()
	o, err := f.orders.Create(context.Background(), domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor,
		Status: domain.OrderStatusOpen, WalkIn: true, OrderDiscount: domain.Discount{Percent: percent},
		Items: []domain.OrderItem{{ProductID: f.item.ID, Quantity: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func (f freeOrders) invoice(t *testing.T, o domain.Order) domain.Invoice {
	t.Helper()
	inv, err := f.invoices.Create(context.Background(), f.ws.ID, o.ID, f.day, f.day.AddDate(0, 0, 30))
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

// refundItems refunds quantity units of a fulfilled order's only line.
func (f freeOrders) refundItems(t *testing.T, o domain.Order, token string, quantity int, restock bool) {
	t.Helper()
	ctx := context.Background()
	got, err := f.orders.Get(ctx, f.ws.ID, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := domain.SaleReversal{Token: token, Kind: domain.SaleRefund, Date: f.day, Reason: "Brought back", Quote: true,
		Items: map[int]domain.ReturnItem{got.Items[0].ID: {Quantity: quantity, Restock: restock}}}
	q, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, f.actor, r)
	if err != nil {
		t.Fatalf("quote %s: %v", token, err)
	}
	r.Quote, r.Confirmation = false, q.Confirmation
	for range 2 { // the second is a repeat of the same form
		if _, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, f.actor, r); err != nil {
			t.Fatalf("refund %s: %v", token, err)
		}
	}
}

// want checks every account of the business and that its books balance.
func (f freeOrders) want(t *testing.T, books map[string]int64, when string) {
	t.Helper()
	f.sameBooks(t, f.ws.ID, books, when)
	f.booksBalanceAsOf(t, f.ws, f.day, when)
}

// The issue's example: one item given away at the counter, three on an
// order invoiced later. The books hold the cost of all four.
func TestFreeInvoicedOrderPostsItsCost(t *testing.T) {
	f := newFreeOrders(t, "free-issue")
	ctx := context.Background()
	sale, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor,
		Status: domain.OrderStatusOpen, WalkIn: true, ClientToken: "free-counter", OrderDiscount: domain.Discount{Percent: 100},
		Items: []domain.OrderItem{{ProductID: f.item.ID, Quantity: 1}}}, nil, f.ws.CreatedBy, f.day)
	if err != nil {
		t.Fatal(err)
	}
	f.want(t, map[string]int64{"5100": 400, "1160": -400}, "free counter sale")

	o := f.payLater(t, 100)
	f.want(t, map[string]int64{"5100": 400, "1160": -400}, "free order placed")
	inv := f.invoice(t, o)
	if inv.Amount != 0 {
		t.Fatalf("invoice for %v, want 0", inv.Amount)
	}
	after := map[string]int64{"5100": 1600, "1160": -1600}
	f.want(t, after, "free order invoiced")
	if d := f.journalDate(t, f.ws.ID, invoiceCostSource(inv.ID)); !d.Equal(f.day) {
		t.Errorf("cost dated %v, want the invoice's day %v", d, f.day)
	}
	if n := f.journalsFor(t, f.ws.ID, "invoice-issue:"); n != 0 {
		t.Errorf("a $0.00 invoice posted %d revenue journals, want 0", n)
	}
	if err := f.orders.SetStatus(ctx, f.ws.ID, o.ID, domain.OrderStatusFulfilled); err != nil {
		t.Fatal(err)
	}
	f.want(t, after, "free order fulfilled")

	// The counter sale already has an invoice and holds its own cost:
	// invoicing it again is refused, and posting for its invoice adds nothing.
	if _, err := f.invoices.Create(ctx, f.ws.ID, sale.ID, f.day, f.day); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("invoicing a counter sale: %v, want ErrDuplicate", err)
	}
	var saleInvoice int
	if err := f.pool.QueryRow(ctx, `SELECT id FROM invoices WHERE workspace_id = $1 AND order_id = $2`, f.ws.ID, sale.ID).Scan(&saleInvoice); err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := postInvoiceIssue(ctx, tx, f.ws.ID, saleInvoice, f.ws.CreatedBy); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	f.want(t, after, "counter sale's invoice posted again")
	f.sameBooks(t, f.other.ID, map[string]int64{}, "another business")
}

// The same invoice form sent several times at once, and again later.
func TestFreeInvoiceRetryPostsCostOnce(t *testing.T) {
	f := newFreeOrders(t, "free-retry")
	o := f.payLater(t, 100)
	create := func(int) error {
		_, err := f.invoices.Create(context.Background(), f.ws.ID, o.ID, f.day, f.day)
		return err
	}
	created := 0
	for i, err := range append(raceSame(dupAttempts, create), create(0)) {
		if err == nil {
			created++
		} else if !errors.Is(err, ErrDuplicate) {
			t.Errorf("attempt %d: %v", i, err)
		}
	}
	if n := f.journalsFor(t, f.ws.ID, "invoice-cost:"); created != 1 || n != 1 {
		t.Fatalf("%d invoices and %d cost journals, want 1 each", created, n)
	}
	f.want(t, map[string]int64{"5100": 1200, "1160": -1200}, "invoice sent repeatedly")
}

// Voiding puts the cost back once, however often it is sent, and an order
// cannot be invoiced a second time after a void.
func TestFreeInvoiceVoidReturnsCostOnce(t *testing.T) {
	f := newFreeOrders(t, "free-void")
	ctx := context.Background()
	o := f.payLater(t, 100)
	inv := f.invoice(t, o)
	f.want(t, map[string]int64{"5100": 1200, "1160": -1200}, "invoiced")
	void := func(int) error {
		return f.invoices.SetStatus(ctx, f.ws.ID, inv.ID, domain.InvoiceStatusVoid, f.day)
	}
	voided := 0
	for i, err := range append(raceSame(dupAttempts, void), void(0)) {
		if err == nil {
			voided++
		} else if !errors.Is(err, ErrStatusChange) {
			t.Errorf("void %d: %v", i, err)
		}
	}
	if n := f.journalsFor(t, f.ws.ID, "invoice-cost-reversal:"); voided != 1 || n != 1 {
		t.Fatalf("%d voids and %d cost reversals, want 1 each", voided, n)
	}
	f.want(t, map[string]int64{}, "voided")
	if _, err := f.invoices.Create(ctx, f.ws.ID, o.ID, f.day, f.day); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("second invoice after a void: %v, want ErrDuplicate", err)
	}
	f.want(t, map[string]int64{}, "second invoice refused")
}

// Refunding a free order returns the cost its invoice posted. It must not
// also post a backdated counter sale with the same cost.
func TestFreeInvoicedOrderRefundReturnsCostOnce(t *testing.T) {
	f := newFreeOrders(t, "free-refund")
	ctx := context.Background()
	finish := func(o domain.Order, invoiceID int) {
		t.Helper()
		if err := f.invoices.SetStatus(ctx, f.ws.ID, invoiceID, domain.InvoiceStatusPaid, f.day); err != nil {
			t.Fatal(err)
		}
		if err := f.orders.SetStatus(ctx, f.ws.ID, o.ID, domain.OrderStatusFulfilled); err != nil {
			t.Fatal(err)
		}
	}
	o := f.payLater(t, 100)
	inv := f.invoice(t, o)
	finish(o, inv.ID)
	f.want(t, map[string]int64{"5100": 1200, "1160": -1200}, "paid and fulfilled")
	f.refundItems(t, o, "one-damaged", 1, false)
	f.want(t, map[string]int64{"5100": 800, "5190": 400, "1160": -1200}, "one damaged")
	f.refundItems(t, o, "two-back", 2, true)
	f.want(t, map[string]int64{"5190": 400, "1160": -400}, "the other two back on the shelf")
	if n := f.journalsFor(t, f.ws.ID, "pos-sale:"); n != 0 {
		t.Errorf("the refund posted %d backdated counter sales, want 0", n)
	}

	// A $0.00 invoice from before the fix has no journal at all. Its refund
	// still posts the cost and takes it back, so the books do not move.
	old := f.payLater(t, 100)
	var oldInvoice int
	if err := f.pool.QueryRow(ctx, `INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, status)
		VALUES ($1, $2, $3, $4, $4, 0, 'unpaid') RETURNING id`, f.ws.ID, inv.Number+1, old.ID, f.day).Scan(&oldInvoice); err != nil {
		t.Fatal(err)
	}
	finish(old, oldInvoice)
	f.refundItems(t, old, "old-back", 3, true)
	f.want(t, map[string]int64{"5190": 400, "1160": -400}, "older free order refunded")
	if n := f.journalsFor(t, f.ws.ID, fmt.Sprintf("pos-sale:%d", old.ID)); n != 1 {
		t.Errorf("older free order: %d sale journals, want 1", n)
	}
}

// An order with one line free and one paid already posted its whole cost.
func TestPartlyFreeInvoicedOrderPostsWholeCost(t *testing.T) {
	f := newFreeOrders(t, "free-part")
	o, err := f.orders.Create(context.Background(), domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor,
		Status: domain.OrderStatusOpen, WalkIn: true, Items: []domain.OrderItem{
			{ProductID: f.item.ID, Quantity: 2, LineDiscount: domain.Discount{Percent: 100}},
			{ProductID: f.item.ID, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	f.invoice(t, o)
	f.want(t, map[string]int64{"1150": 1000, "4090": -1000, "5100": 1200, "1160": -1200}, "partly free order invoiced")
}
