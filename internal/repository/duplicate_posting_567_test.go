package repository

// #567 duplicate-posting audit: every path that posts to the ledger posts
// one journal per business event when the same request arrives twice at
// once (a double tap, an HTTP retry that overlaps the first) and when it
// is retried after the first attempt failed part way through its
// transaction. Each test races the same request from several goroutines,
// checks that exactly one business record and one journal exist, then
// retries again and checks the books did not move. Skipped without
// TEST_DATABASE_URL; run with -race.

import (
	"context"
	"errors"
	"maps"
	"sync"
	"testing"

	"aumkeeper/internal/domain"
)

// dupAttempts is how many copies of one request race each other.
const dupAttempts = 8

// raceSame runs fn from n goroutines released together and returns each
// result.
func raceSame(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = fn(i)
		}()
	}
	close(start)
	wg.Wait()
	return errs
}

// journalsFor counts the workspace's journals whose source key starts with
// prefix, posted or not: an unposted header left behind would be a
// duplicate too.
func (f posFixture) journalsFor(t *testing.T, ws int, prefix string) int {
	t.Helper()
	return f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND starts_with(source_key, $2)`, ws, prefix)
}

// sameBooks fails unless every account total of the workspace equals want
// (an account that nets to zero counts as absent).
func (f posFixture) sameBooks(t *testing.T, ws int, want map[string]int64, when string) {
	t.Helper()
	nonzero := func(m map[string]int64) map[string]int64 {
		out := maps.Clone(m)
		maps.DeleteFunc(out, func(_ string, v int64) bool { return v == 0 })
		return out
	}
	if got := f.accountTotals(t, ws); !maps.Equal(nonzero(got), nonzero(want)) {
		t.Errorf("%s: the books moved: %v, want %v", when, got, want)
	}
}

// setAccountActive archives or restores one of the workspace's accounts.
// An archived account makes the journal fail after the business rows of
// the same transaction are written: a failure part way through.
func (f posFixture) setAccountActive(t *testing.T, ws int, code string, active bool) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `UPDATE accounting_accounts SET active = $3 WHERE workspace_id = $1 AND code = $2`, ws, code, active); err != nil {
		t.Fatal(err)
	}
}

// Counter sale (pos-sale:<order>): the one-time client token.
func TestDuplicatePostingCounterSaleRace(t *testing.T) {
	f := newPOSFixture(t, "dup-sale")
	ctx := context.Background()
	if err := setTestRate(ctx, f.orders, f.ws.ID, 0); err != nil {
		t.Fatal(err)
	}
	tea := f.product(t, f.ws, "TEA", 4, 1.5)
	sale := func(token string) (domain.Order, error) {
		return f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor, Status: domain.OrderStatusOpen,
			WalkIn: true, ClientToken: token, Items: []domain.OrderItem{{ProductID: tea.ID, Quantity: 1}}},
			[]domain.InvoicePayment{{Amount: 4, Method: domain.PayCash}}, f.actor.ID, f.day)
	}
	stock := func() int { return f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, tea.ID) }

	ids := make([]int, dupAttempts)
	errs := raceSame(dupAttempts, func(i int) error {
		o, err := sale("dup-sale-race")
		if err == nil {
			ids[i] = o.ID
		}
		var placed *ErrAlreadyPlaced
		if errors.As(err, &placed) {
			ids[i] = placed.ID
			return nil
		}
		return err
	})
	for i, err := range errs {
		if err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
		if ids[i] != ids[0] || ids[i] == 0 {
			t.Fatalf("one sale form placed orders %v", ids)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, f.ws.ID); n != 1 {
		t.Fatalf("%d orders from one form submitted %d times at once", n, dupAttempts)
	}
	if n := f.journalsFor(t, f.ws.ID, "pos-sale:"); n != 1 {
		t.Fatalf("%d sale journals, want 1", n)
	}
	books := f.accountTotals(t, f.ws.ID)
	if books["1100"] != 400 || books["4090"] != -400 || books["5100"] != 150 || books["1160"] != -150 || stock() != 99 {
		t.Fatalf("one sale of $4 (cost $1.50): books %v, stock %d", books, stock())
	}

	// A late retry of the same form changes nothing.
	var placed *ErrAlreadyPlaced
	if _, err := sale("dup-sale-race"); !errors.As(err, &placed) || placed.ID != ids[0] {
		t.Fatalf("late retry: %v", err)
	}
	f.sameBooks(t, f.ws.ID, books, "late retry")

	// Fails after the order, invoice and payment are written: nothing stays.
	f.setAccountActive(t, f.ws.ID, "4090", false)
	if _, err := sale("dup-sale-crash"); err == nil {
		t.Fatal("the sale went through without its journal")
	}
	if n := f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1 AND client_token = 'dup-sale-crash'`, f.ws.ID); n != 0 || stock() != 99 {
		t.Fatalf("a failed sale left %d orders and stock %d", n, stock())
	}
	f.sameBooks(t, f.ws.ID, books, "failed sale")
	// The retry of the same form after the failure posts once, at once.
	f.setAccountActive(t, f.ws.ID, "4090", true)
	errs = raceSame(dupAttempts, func(int) error {
		_, err := sale("dup-sale-crash")
		if again := (*ErrAlreadyPlaced)(nil); errors.As(err, &again) {
			return nil
		}
		return err
	})
	for i, err := range errs {
		if err != nil {
			t.Fatalf("retry %d after the failure: %v", i, err)
		}
	}
	if n := f.journalsFor(t, f.ws.ID, "pos-sale:"); n != 2 || stock() != 98 {
		t.Fatalf("after the retried sale: %d sale journals, stock %d; want 2 and 98", n, stock())
	}
	books["1100"] += 400
	books["4090"] -= 400
	books["5100"] += 150
	books["1160"] -= 150
	f.sameBooks(t, f.ws.ID, books, "retried sale")
}

// invoicedOrder places an open order for an invoice: $40, $15 cost.
func (f posFixture) invoicedOrder(t *testing.T, sku string) domain.Order {
	t.Helper()
	p := f.product(t, f.ws, sku, 20, 7.5)
	o, err := f.orders.Create(context.Background(), domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor,
		Status: domain.OrderStatusOpen, WalkIn: true, Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// Invoice issue (invoice-issue:<invoice>, invoice-cost:<invoice>): one
// invoice per order, by a unique index.
func TestDuplicatePostingInvoiceIssueRace(t *testing.T) {
	f := newPOSFixture(t, "dup-issue")
	ctx := context.Background()
	if err := setTestRate(ctx, f.orders, f.ws.ID, 0); err != nil {
		t.Fatal(err)
	}
	invoices := NewInvoiceRepository(f.repos)
	o := f.invoicedOrder(t, "DESK")
	issue := func(orderID int) error {
		_, err := invoices.Create(ctx, f.ws.ID, orderID, f.day, f.day.AddDate(0, 0, 30))
		return err
	}

	created := 0
	for i, err := range raceSame(dupAttempts, func(int) error { return issue(o.ID) }) {
		switch {
		case err == nil:
			created++
		case !errors.Is(err, ErrDuplicate):
			t.Errorf("attempt %d: %v", i, err)
		}
	}
	if created != 1 {
		t.Fatalf("%d invoices issued for one order, want 1", created)
	}
	if issued, cost := f.journalsFor(t, f.ws.ID, "invoice-issue:"), f.journalsFor(t, f.ws.ID, "invoice-cost:"); issued != 1 || cost != 1 {
		t.Fatalf("%d issue and %d cost journals, want 1 each", issued, cost)
	}
	books := f.accountTotals(t, f.ws.ID)
	if books["1150"] != 4000 || books["4090"] != -4000 || books["5100"] != 1500 || books["1160"] != -1500 {
		t.Fatalf("one $40 invoice (cost $15): %v", books)
	}
	if err := issue(o.ID); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("late retry: %v", err)
	}
	f.sameBooks(t, f.ws.ID, books, "late retry")

	// Fails after the invoice row is written: no invoice, no journal; the
	// retry issues it once.
	next := f.invoicedOrder(t, "LAMP")
	f.setAccountActive(t, f.ws.ID, "1150", false)
	if err := issue(next.ID); err == nil {
		t.Fatal("the invoice was issued without its journal")
	}
	if n := f.count(t, `SELECT COUNT(*) FROM invoices WHERE workspace_id = $1 AND order_id = $2`, f.ws.ID, next.ID); n != 0 {
		t.Fatalf("a failed issue left %d invoices", n)
	}
	f.sameBooks(t, f.ws.ID, books, "failed issue")
	f.setAccountActive(t, f.ws.ID, "1150", true)
	created = 0
	for _, err := range raceSame(dupAttempts, func(int) error { return issue(next.ID) }) {
		if err == nil {
			created++
		} else if !errors.Is(err, ErrDuplicate) {
			t.Errorf("retry after the failure: %v", err)
		}
	}
	if created != 1 || f.journalsFor(t, f.ws.ID, "invoice-issue:") != 2 {
		t.Fatalf("retried issue: %d created, %d issue journals; want 1 and 2", created, f.journalsFor(t, f.ws.ID, "invoice-issue:"))
	}
}

// invoiceFor issues an invoice for a new $40 order.
func (f posFixture) invoiceFor(t *testing.T, sku string) domain.Invoice {
	t.Helper()
	inv, err := NewInvoiceRepository(f.repos).Create(context.Background(), f.ws.ID, f.invoicedOrder(t, sku).ID, f.day, f.day.AddDate(0, 0, 30))
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

// Invoice payment (invoice-payment:<payment>): the form's one-time key,
// unique per workspace, checked under the workspace and invoice locks.
func TestDuplicatePostingInvoicePaymentRace(t *testing.T) {
	f := newPOSFixture(t, "dup-pay")
	ctx := context.Background()
	if err := setTestRate(ctx, f.orders, f.ws.ID, 0); err != nil {
		t.Fatal(err)
	}
	invoices := NewInvoiceRepository(f.repos)
	inv := f.invoiceFor(t, "CHAIR")
	pay := func(key string, dollars float64) error {
		_, err := invoices.AddPayment(ctx, f.ws.ID, inv.ID, domain.InvoicePayment{PaidOn: f.day, Amount: dollars, Method: domain.PayCash, RequestKey: key}, f.actor.ID)
		return err
	}
	before := f.accountTotals(t, f.ws.ID)

	for i, err := range raceSame(dupAttempts, func(int) error { return pay("dup-pay-race-000001", 15) }) {
		if err != nil {
			t.Errorf("attempt %d: %v", i, err)
		}
	}
	rows := func() int {
		return f.count(t, `SELECT COUNT(*) FROM invoice_payments WHERE workspace_id = $1`, f.ws.ID)
	}
	if rows() != 1 || f.journalsFor(t, f.ws.ID, "invoice-payment:") != 1 {
		t.Fatalf("one payment form sent %d times at once: %d payments, %d journals; want 1 and 1",
			dupAttempts, rows(), f.journalsFor(t, f.ws.ID, "invoice-payment:"))
	}
	before["1100"] += 1500
	before["1150"] -= 1500
	f.sameBooks(t, f.ws.ID, before, "$15 paid once")
	if err := pay("dup-pay-race-000001", 15); err != nil {
		t.Fatalf("late retry: %v", err)
	}
	f.sameBooks(t, f.ws.ID, before, "late retry")

	// Fails after the payment row and the invoice balance are written.
	f.setAccountActive(t, f.ws.ID, "1100", false)
	if err := pay("dup-pay-crash-000001", 10); err == nil {
		t.Fatal("the payment was recorded without its journal")
	}
	if rows() != 1 || f.count(t, `SELECT (amount_paid * 100)::int FROM invoices WHERE id = $1`, inv.ID) != 1500 {
		t.Fatalf("a failed payment left %d payments", rows())
	}
	f.sameBooks(t, f.ws.ID, before, "failed payment")
	f.setAccountActive(t, f.ws.ID, "1100", true)
	for _, err := range raceSame(dupAttempts, func(int) error { return pay("dup-pay-crash-000001", 10) }) {
		if err != nil {
			t.Errorf("retry after the failure: %v", err)
		}
	}
	if rows() != 2 || f.journalsFor(t, f.ws.ID, "invoice-payment:") != 2 {
		t.Fatalf("retried payment: %d payments, %d journals; want 2 and 2", rows(), f.journalsFor(t, f.ws.ID, "invoice-payment:"))
	}
	before["1100"] += 1000
	before["1150"] -= 1000
	f.sameBooks(t, f.ws.ID, before, "retried payment")
}

// Payment removal (invoice-payment-reversal:<payment>): the payment row is
// deleted under the invoice lock, so a second removal finds nothing.
func TestDuplicatePostingPaymentRemovalRace(t *testing.T) {
	f := newPOSFixture(t, "dup-unpay")
	ctx := context.Background()
	if err := setTestRate(ctx, f.orders, f.ws.ID, 0); err != nil {
		t.Fatal(err)
	}
	invoices := NewInvoiceRepository(f.repos)
	inv := f.invoiceFor(t, "SHELF")
	issued := f.accountTotals(t, f.ws.ID)
	if _, err := invoices.AddPayment(ctx, f.ws.ID, inv.ID, domain.InvoicePayment{PaidOn: f.day, Amount: 40, Method: domain.PayCash, RequestKey: "dup-unpay-000000001"}, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	var paymentID int
	if err := f.pool.QueryRow(ctx, `SELECT id FROM invoice_payments WHERE workspace_id = $1 AND invoice_id = $2`, f.ws.ID, inv.ID).Scan(&paymentID); err != nil {
		t.Fatal(err)
	}

	removed := 0
	for i, err := range raceSame(dupAttempts, func(int) error { return invoices.DeletePayment(ctx, f.ws.ID, inv.ID, paymentID) }) {
		switch {
		case err == nil:
			removed++
		case !errors.Is(err, ErrNotFound):
			t.Errorf("attempt %d: %v", i, err)
		}
	}
	if removed != 1 || f.journalsFor(t, f.ws.ID, "invoice-payment-reversal:") != 1 {
		t.Fatalf("one removal sent %d times at once: %d removed, %d reversal journals; want 1 and 1",
			dupAttempts, removed, f.journalsFor(t, f.ws.ID, "invoice-payment-reversal:"))
	}
	f.sameBooks(t, f.ws.ID, issued, "payment removed once")
	if err := invoices.DeletePayment(ctx, f.ws.ID, inv.ID, paymentID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("late retry: %v", err)
	}
	f.sameBooks(t, f.ws.ID, issued, "late retry")
	if n := f.count(t, `SELECT (amount_paid * 100)::int FROM invoices WHERE id = $1`, inv.ID); n != 0 {
		t.Fatalf("invoice shows %d cents paid after the payment was removed", n)
	}
}

// Invoice status (invoice-issue-reversal:<invoice> on void; a balancing
// invoice-payment:<payment> on mark paid): only an unpaid invoice changes,
// under the invoice lock.
func TestDuplicatePostingInvoiceStatusRace(t *testing.T) {
	f := newPOSFixture(t, "dup-status")
	ctx := context.Background()
	if err := setTestRate(ctx, f.orders, f.ws.ID, 0); err != nil {
		t.Fatal(err)
	}
	invoices := NewInvoiceRepository(f.repos)
	for _, c := range []struct {
		status, sku, prefix string
	}{
		{domain.InvoiceStatusVoid, "VOID", "invoice-issue-reversal:"},
		{domain.InvoiceStatusPaid, "PAID", "invoice-payment:"},
	} {
		inv := f.invoiceFor(t, c.sku)
		changed := 0
		for i, err := range raceSame(dupAttempts, func(int) error { return invoices.SetStatus(ctx, f.ws.ID, inv.ID, c.status, f.day) }) {
			switch {
			case err == nil:
				changed++
			case !errors.Is(err, ErrStatusChange):
				t.Errorf("%s attempt %d: %v", c.status, i, err)
			}
		}
		if changed != 1 || f.journalsFor(t, f.ws.ID, c.prefix) != 1 {
			t.Fatalf("%s sent %d times at once: %d changed, %d %s journals; want 1 and 1",
				c.status, dupAttempts, changed, f.journalsFor(t, f.ws.ID, c.prefix), c.prefix)
		}
		books := f.accountTotals(t, f.ws.ID)
		if err := invoices.SetStatus(ctx, f.ws.ID, inv.ID, c.status, f.day); !errors.Is(err, ErrStatusChange) {
			t.Fatalf("%s late retry: %v", c.status, err)
		}
		f.sameBooks(t, f.ws.ID, books, c.status+" late retry")
	}
	if b := f.accountTotals(t, f.ws.ID); b["1150"] != 0 || b["1141"] != 4000 {
		t.Fatalf("one void and one $40 marked paid: receivables %d, noncash clearing %d; want 0 and 4000", b["1150"], b["1141"])
	}
}

// Cash drawer (drawer-float:<day>, drawer-movement:<id>, drawer-close:<day>):
// the day's row, the movement token and the close token, all under the
// workspace lock.
func TestDuplicatePostingDrawerRace(t *testing.T) {
	d := newDrawerDays(t, "dup-drawer")
	ctx := context.Background()
	record := func(a domain.DrawerAction) error {
		return d.drawers.Record(ctx, d.f.ws.ID, d.f.ws.CreatedBy, d.f.day, a)
	}
	race := func(what string, a domain.DrawerAction) {
		t.Helper()
		for i, err := range raceSame(dupAttempts, func(int) error { return record(a) }) {
			if err != nil {
				t.Fatalf("%s attempt %d: %v", what, i, err)
			}
		}
	}

	race("open", domain.DrawerAction{Kind: "open", Token: "dup-open", Cents: 10_000})
	payout := domain.DrawerAction{Kind: "paid_out", Token: "dup-out", Cents: 500, Note: "Courier"}
	race("pay-out", payout)
	movements := func() int {
		return d.f.count(t, `SELECT COUNT(*) FROM cash_drawer_movements WHERE workspace_id = $1`, d.f.ws.ID)
	}
	if d.floatJournals() != 1 || movements() != 1 || d.f.journalsFor(t, d.f.ws.ID, "drawer-movement:") != 1 || d.balance("1100") != 9_500 {
		t.Fatalf("float and pay-out each sent %d times: %d float journals, %d movements, %d movement journals, cash %d",
			dupAttempts, d.floatJournals(), movements(), d.f.journalsFor(t, d.f.ws.ID, "drawer-movement:"), d.balance("1100"))
	}
	books := d.f.accountTotals(t, d.f.ws.ID)
	if err := record(payout); err != nil {
		t.Fatalf("late pay-out retry: %v", err)
	}
	d.f.sameBooks(t, d.f.ws.ID, books, "late pay-out retry")

	// Fails after the movement row is written: nothing stays; the retry
	// posts once.
	payin := domain.DrawerAction{Kind: "paid_in", Token: "dup-in", Cents: 2_000, Note: "Change from bank"}
	d.f.setAccountActive(t, d.f.ws.ID, "1131", false)
	if err := record(payin); err == nil {
		t.Fatal("the paid-in was recorded without its journal")
	}
	if movements() != 1 {
		t.Fatalf("a failed paid-in left %d movements", movements())
	}
	d.f.sameBooks(t, d.f.ws.ID, books, "failed paid-in")
	d.f.setAccountActive(t, d.f.ws.ID, "1131", true)
	race("paid-in retry", payin)
	if movements() != 2 || d.f.journalsFor(t, d.f.ws.ID, "drawer-movement:") != 2 || d.balance("1100") != 11_500 {
		t.Fatalf("retried paid-in: %d movements, %d journals, cash %d; want 2, 2 and 11500",
			movements(), d.f.journalsFor(t, d.f.ws.ID, "drawer-movement:"), d.balance("1100"))
	}

	// Counted $2 short: one close and one over/short journal.
	dr, err := d.drawers.Read(ctx, d.f.ws.ID, d.f.day)
	if err != nil {
		t.Fatal(err)
	}
	closeDay := domain.DrawerAction{Kind: "close", Token: "dup-close", Review: dr.Review, Note: "Two dollars short",
		Counted: map[string]int64{domain.PayCash: 11_300}}
	race("close", closeDay)
	if n := d.f.journalsFor(t, d.f.ws.ID, "drawer-close:"); n != 1 || d.balance("1100") != 11_300 || d.balance("6235") != 200 {
		t.Fatalf("close sent %d times: %d close journals, cash %d, over/short %d; want 1, 11300 and 200",
			dupAttempts, n, d.balance("1100"), d.balance("6235"))
	}
	books = d.f.accountTotals(t, d.f.ws.ID)
	if err := record(closeDay); err != nil {
		t.Fatalf("late close retry: %v", err)
	}
	d.f.sameBooks(t, d.f.ws.ID, books, "late close retry")
	if n := d.f.journalsFor(t, d.f.ws.ID, "drawer-"); n != 4 {
		t.Errorf("%d drawer journals, want float, two movements and the close", n)
	}
}

// Refund or void (pos-reversal:<reversal>): the reversal token, unique per
// sale, checked under the order lock. The concurrent replay of a confirmed
// reversal is TestSaleReversalReconcilesFullRefund; this adds the retry
// after a failure part way through and a wider race.
func TestDuplicatePostingSaleReversalRetry(t *testing.T) {
	f := newPOSFixture(t, "dup-refund")
	ctx := context.Background()
	if err := setTestRate(ctx, f.orders, f.ws.ID, 0); err != nil {
		t.Fatal(err)
	}
	tea := f.product(t, f.ws, "TEA", 4, 1.5)
	o, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor, Status: domain.OrderStatusOpen,
		WalkIn: true, ClientToken: "dup-refund-sale", Items: []domain.OrderItem{{ProductID: tea.ID, Quantity: 2}}},
		[]domain.InvoicePayment{{Amount: 8, Method: domain.PayCash}}, f.actor.ID, f.day)
	if err != nil {
		t.Fatal(err)
	}
	sold, err := f.orders.Get(ctx, f.ws.ID, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	request := domain.SaleReversal{Token: "dup-refund-token", Kind: domain.SaleRefund, Date: f.day, Reason: "Returned", Quote: true,
		Items: map[int]domain.ReturnItem{sold.Items[0].ID: {Quantity: 1, Restock: true}}}
	quote, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, f.actor, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Quote, request.Confirmation = false, quote.Confirmation
	books := f.accountTotals(t, f.ws.ID)
	stock := func() int { return f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, tea.ID) }

	// Fails after the reversal, its lines and the restock are written.
	f.setAccountActive(t, f.ws.ID, "4090", false)
	if _, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, f.actor, request); err == nil {
		t.Fatal("the refund went through without its journal")
	}
	if n := f.count(t, `SELECT COUNT(*) FROM sale_reversals WHERE order_id = $1`, o.ID); n != 0 || stock() != 98 {
		t.Fatalf("a failed refund left %d reversals and stock %d", n, stock())
	}
	f.sameBooks(t, f.ws.ID, books, "failed refund")
	f.setAccountActive(t, f.ws.ID, "4090", true)

	ids := make([]int, dupAttempts)
	for i, err := range raceSame(dupAttempts, func(i int) error {
		r, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, f.actor, request)
		ids[i] = r.ID
		return err
	}) {
		if err != nil {
			t.Fatalf("retry %d after the failure: %v", i, err)
		}
		if ids[i] == 0 || ids[i] != ids[0] {
			t.Fatalf("one refund made reversals %v", ids)
		}
	}
	if n := f.journalsFor(t, f.ws.ID, "pos-reversal:"); n != 1 || stock() != 99 {
		t.Fatalf("refund retried %d times at once: %d reversal journals, stock %d; want 1 and 99", dupAttempts, n, stock())
	}
	books["1100"] -= 400
	books["4090"] += 400
	books["5100"] -= 150
	books["1160"] += 150
	f.sameBooks(t, f.ws.ID, books, "one refund of $4")
	if _, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, f.actor, request); err != nil {
		t.Fatalf("late retry: %v", err)
	}
	f.sameBooks(t, f.ws.ID, books, "late retry")
}
