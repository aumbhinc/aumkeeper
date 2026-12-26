package repository

// #1657 against a real database: cash recorded or removed for a day before
// the first drawer day after the owner confirmed the opening adjustment.
// Skipped without TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// lateCash is a $20.00 invoice issued on Monday, before the drawer's first
// day, with the drawer store and invoice repository of one business.
type lateCash struct {
	*drawerDays
	invoices InvoiceRepository
	invoice  int
	mon      time.Time
}

func newLateCash(t *testing.T, tag string) *lateCash {
	t.Helper()
	d := newDrawerDays(t, tag)
	ctx := context.Background()
	if _, err := d.f.pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, d.f.ws.ID); err != nil {
		t.Fatal(err)
	}
	mon := d.f.day.AddDate(0, 0, -1)
	item := d.f.product(t, d.f.ws, "LATE20", 20, 5)
	cust, err := NewCustomerRepository(d.f.repos).Create(ctx, domain.Customer{WorkspaceID: d.f.ws.ID, Company: "Late Payer", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	o, err := d.f.orders.Create(ctx, domain.Order{WorkspaceID: d.f.ws.ID, CustomerID: cust.ID, OrderDate: mon, Status: "open",
		Items: []domain.OrderItem{{ProductID: item.ID, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	invoices := NewInvoiceRepository(d.f.repos)
	inv, err := invoices.Create(ctx, d.f.ws.ID, o.ID, mon, mon.AddDate(0, 0, 30))
	if err != nil {
		t.Fatal(err)
	}
	if inv.Amount != 20 {
		t.Fatalf("invoice for %v, want 20", inv.Amount)
	}
	return &lateCash{drawerDays: d, invoices: invoices, invoice: inv.ID, mon: mon}
}

// pay records a cash payment on the invoice, dated Monday.
func (l *lateCash) pay(dollars float64) {
	l.t.Helper()
	if _, err := l.invoices.AddPayment(context.Background(), l.f.ws.ID, l.invoice,
		domain.InvoicePayment{PaidOn: l.mon, Amount: dollars, Method: domain.PayCash}, l.f.ws.CreatedBy); err != nil {
		l.t.Fatal(err)
	}
}

// removePayments removes every payment on the invoice, as a correction.
func (l *lateCash) removePayments() {
	l.t.Helper()
	ctx := context.Background()
	list, err := l.invoices.List(ctx, l.f.ws.ID, 10)
	if err != nil {
		l.t.Fatal(err)
	}
	for _, inv := range list {
		if inv.ID != l.invoice {
			continue
		}
		for _, p := range inv.Payments {
			if err := l.invoices.DeletePayment(ctx, l.f.ws.ID, l.invoice, p.ID); err != nil {
				l.t.Fatal(err)
			}
		}
	}
}

func (l *lateCash) opening() CashOpening {
	l.t.Helper()
	st, err := l.drawers.CashOpening(context.Background(), l.f.ws.ID)
	if err != nil {
		l.t.Fatal(err)
	}
	return st
}

// confirm confirms the amount the page shows, as the owner.
func (l *lateCash) confirm() {
	l.t.Helper()
	st := l.opening()
	if _, err := l.drawers.AdjustCashOpening(context.Background(), l.f.ws.ID, l.f.ws.CreatedBy, st.HistoryCents, len(st.Adjustments)); err != nil {
		l.t.Fatal(err)
	}
}

// openAndClose opens and closes the drawer on day at the same count.
func (l *lateCash) openAndClose(day time.Time, counted int64) {
	l.t.Helper()
	l.open(day, counted)
	l.close(day, counted)
}

// The issue's steps: $5.00 of Monday's cash is recorded after the first
// drawer day and confirmed, then the other $15.00 is recorded. The page
// shows the $15.00 again, a further adjustment clears it, and Cash on hand
// equals the counted drawer.
func TestCashOpeningLateCashAfterAdjustment(t *testing.T) {
	l := newLateCash(t, "opening-late-cash")
	ctx := context.Background()
	tue := l.f.day
	l.openAndClose(tue, 12_000) // the $20.00 is in the count
	l.pay(5)
	if st := l.opening(); st.HistoryCents != 500 || st.Adjusted {
		t.Fatalf("before confirming: %+v", st)
	}
	l.confirm()
	if l.balance("1100") != 12_000 {
		t.Fatalf("after the first adjustment cash on hand is %d, want 12000", l.balance("1100"))
	}

	l.pay(15)
	for i := 1; i <= 2; i++ {
		l.openAndClose(tue.AddDate(0, 0, i), 12_000)
	}
	st := l.opening()
	if st.HistoryCents != 1_500 || !st.Adjusted || len(st.Adjustments) != 1 || st.Adjustments[0].Cents != 500 {
		t.Fatalf("the late $15.00 is not shown for review: %+v", st)
	}
	if l.balance("1100") != 13_500 {
		t.Fatalf("before the further adjustment cash on hand is %d, want 13500", l.balance("1100"))
	}

	// A review from before the first adjustment, another business's owner
	// and an admin are refused; nothing posts.
	if _, err := l.drawers.AdjustCashOpening(ctx, l.f.ws.ID, l.f.ws.CreatedBy, 1_500, 0); !errors.Is(err, ErrOpeningChanged) {
		t.Fatalf("stale review: %v", err)
	}
	if _, err := l.drawers.AdjustCashOpening(ctx, l.f.ws.ID, l.f.other.CreatedBy, 1_500, 1); !errors.Is(err, ErrDrawerRole) {
		t.Fatalf("other business's owner: %v", err)
	}
	if n := l.journalsLike("drawer-opening-adjustment%"); n != 1 {
		t.Fatalf("%d adjustment journals after refusals, want 1", n)
	}

	// Confirmed twice at once, then again with the same review: one entry.
	a, b := registerRace(func(string) error {
		_, err := l.drawers.AdjustCashOpening(ctx, l.f.ws.ID, l.f.ws.CreatedBy, 1_500, 1)
		return err
	})
	if a != nil || b != nil {
		t.Fatalf("concurrent confirm: %v / %v", a, b)
	}
	if _, err := l.drawers.AdjustCashOpening(ctx, l.f.ws.ID, l.f.ws.CreatedBy, 1_500, 1); err != nil {
		t.Fatalf("repeat confirm: %v", err)
	}
	if n := l.journalsLike("drawer-opening-adjustment%"); n != 2 {
		t.Fatalf("%d adjustment journals, want 2", n)
	}
	if got := l.f.journalDate(t, l.f.ws.ID, "drawer-opening-adjustment:2"); !got.Equal(tue.AddDate(0, 0, -1)) {
		t.Errorf("further adjustment dated %v, want the day before the first drawer day", got)
	}
	if l.balance("1100") != 12_000 {
		t.Errorf("the till was counted at 12000 cents, Cash on hand is %d", l.balance("1100"))
	}
	if l.balance("3190") != -2_000 {
		t.Errorf("opening balance equity %d, want -2000 (debit balance)", l.balance("3190"))
	}
	st = l.opening()
	if st.HistoryCents != 0 || len(st.Adjustments) != 2 || st.Adjustments[0].Cents != 500 || st.Adjustments[1].Cents != 1_500 {
		t.Errorf("after the further adjustment: %+v", st)
	}

	// The next drawer day posts no float: the books and the till agree.
	floats := l.floatJournals()
	l.openAndClose(tue.AddDate(0, 0, 3), 12_000)
	if l.balance("1100") != 12_000 || l.floatJournals() != floats {
		t.Errorf("next day: cash %d, %d float journals (was %d)", l.balance("1100"), l.floatJournals(), floats)
	}

	// Another business is untouched.
	if n := l.f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key LIKE 'drawer-opening-adjustment%'`, l.f.other.ID); n != 0 {
		t.Errorf("another business has %d adjustment journals", n)
	}
}

// The issue's comment: Monday's $20.00 is confirmed, then removed as a
// correction. The page shows $20.00 less, a further adjustment adds it back
// from Opening balance equity, and Cash on hand equals the counted drawer.
func TestCashOpeningRemovedCashAfterAdjustment(t *testing.T) {
	l := newLateCash(t, "opening-removed-cash")
	tue := l.f.day
	l.pay(20)
	l.openAndClose(tue, 12_000)
	if st := l.opening(); st.HistoryCents != 2_000 {
		t.Fatalf("before confirming: %+v", st)
	}
	l.confirm()
	if l.balance("1100") != 12_000 {
		t.Fatalf("after the first adjustment cash on hand is %d, want 12000", l.balance("1100"))
	}

	l.removePayments()
	for i := 1; i <= 2; i++ {
		l.openAndClose(tue.AddDate(0, 0, i), 12_000)
	}
	st := l.opening()
	if st.HistoryCents != -2_000 || !st.Adjusted || len(st.Adjustments) != 1 {
		t.Fatalf("the removed $20.00 is not shown for review: %+v", st)
	}
	l.confirm()
	if l.balance("1100") != 12_000 {
		t.Errorf("the till was counted at 12000 cents, Cash on hand is %d", l.balance("1100"))
	}
	if l.balance("3190") != 0 || l.balance("1150") != 2_000 {
		t.Errorf("opening balance equity %d, receivables %d; want 0 and the customer's 2000 back", l.balance("3190"), l.balance("1150"))
	}
	st = l.opening()
	if st.HistoryCents != 0 || len(st.Adjustments) != 2 || st.Adjustments[1].Cents != -2_000 {
		t.Errorf("after the further adjustment: %+v", st)
	}
}

// Recording and then removing the same late cash after the adjustment
// leaves nothing to adjust: no further entry posts.
func TestCashOpeningLateCashThatCancelsOutPostsNothing(t *testing.T) {
	l := newLateCash(t, "opening-late-net-zero")
	tue := l.f.day
	l.pay(5)
	l.openAndClose(tue, 12_000)
	l.confirm()
	l.pay(15)
	l.removePayments() // both payments: the confirmed $5.00 too
	l.pay(5)
	if st := l.opening(); st.HistoryCents != 0 || len(st.Adjustments) != 1 {
		t.Fatalf("net zero: %+v", st)
	}
	if _, err := l.drawers.AdjustCashOpening(context.Background(), l.f.ws.ID, l.f.ws.CreatedBy, 0, 1); err != nil {
		t.Fatal(err)
	}
	if n := l.journalsLike("drawer-opening-adjustment%"); n != 1 || l.balance("1100") != 12_000 {
		t.Errorf("%d adjustment journals, cash %d; want 1 and 12000", n, l.balance("1100"))
	}
}
