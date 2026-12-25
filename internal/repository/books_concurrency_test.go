package repository

// Books 20 (#590), interruptions and concurrent postings, against a real
// database. Many people work the same business at once: distinct cash
// sales, the same sale submitted twice, two different payments that
// together overpay one invoice, two refunds of the same last unit, two
// different checks that together overpay one supplier bill, and the
// owner's opening approved twice. Each race must end in one complete
// result or a refusal, never a half-applied one: the journals balance,
// every control account ties to its documents and the stock agrees with
// what was sold. A sale into a closed period is refused whole: no order,
// no invoice, no stock movement and no journal.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

// race runs fn n times at once and returns each call's error.
func race(n int, fn func(i int) error) []error {
	var wg sync.WaitGroup
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = fn(i)
		}(i)
	}
	close(start)
	wg.Wait()
	return errs
}

func succeeded(errs []error) int {
	n := 0
	for _, err := range errs {
		if err == nil {
			n++
		}
	}
	return n
}

func TestBooksConcurrentPostingsAndInterruptions(t *testing.T) {
	f := newPOSFixture(t, "books-race")
	ctx := context.Background()
	pool := f.pool
	owner := int64(f.ws.CreatedBy)
	ws := int64(f.ws.ID)
	actor := domain.User{ID: f.ws.CreatedBy}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	monthStart := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)

	if err := setTestRate(ctx, f.orders, f.ws.ID, 0); err != nil {
		t.Fatal(err)
	}
	if err := accounting.SeedCatalog(ctx, pool, ws); err != nil {
		t.Fatal(err)
	}
	checking := f.accountID(t, f.ws.ID, "1110")
	inventory := f.accountID(t, f.ws.ID, accounting.CodeInventory)

	// The owner's opening, approved twice at once, posts once.
	draft, err := accounting.SaveOpening(ctx, pool, ws, owner, accounting.Opening{
		Date:          monthStart,
		Assets:        []accounting.OpeningBalance{{AccountID: checking, Cents: 500000}},
		Contributions: []accounting.OpeningBalance{{AccountID: f.accountID(t, f.ws.ID, "3100"), Cents: 500000}},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	race(2, func(int) error { _, err := accounting.ApproveOpening(ctx, pool, ws, owner, draft.Version); return err })
	if got := f.codeBalance(t, f.ws.ID, "3100"); got != 500000 {
		t.Fatalf("owner capital after a double approval: %d cents, want 500000", got)
	}
	f.checkEvent(t, f.ws, today, "after opening")

	// Mugs sell for $8.00 and cost $5.00; 100 on hand.
	mug := f.product(t, f.ws, "MUG-"+suffix, 8, 5)
	stock := func() int {
		t.Helper()
		return f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, mug.ID)
	}
	sale := func(token string, qty int) error {
		_, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: today, CreatedBy: actor,
			Status: domain.OrderStatusOpen, WalkIn: true, ClientToken: token, Items: []domain.OrderItem{{ProductID: mug.ID, Quantity: qty}}},
			[]domain.InvoicePayment{{Amount: float64(8 * qty), Method: domain.PayCash}}, f.ws.CreatedBy, today)
		return err
	}

	// 1. Ten different cash sales of one mug at once all go through.
	if errs := race(10, func(i int) error { return sale(fmt.Sprintf("race-%s-%02d", suffix, i), 1) }); succeeded(errs) != 10 {
		t.Fatalf("distinct concurrent sales: %v", errs)
	}
	// 2. The same sale submitted five times at once is placed once.
	errs := race(5, func(int) error { return sale("race-dup-"+suffix, 2) })
	for _, err := range errs {
		var placed *ErrAlreadyPlaced
		if err != nil && !errors.As(err, &placed) {
			t.Errorf("repeated sale: %v, want success or ErrAlreadyPlaced", err)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1 AND client_token = $2`, f.ws.ID, "race-dup-"+suffix); n != 1 {
		t.Fatalf("repeated sale placed %d orders, want 1", n)
	}
	if stock() != 88 {
		t.Fatalf("mugs on hand after 12 sold: %d, want 88", stock())
	}
	f.checkEvent(t, f.ws, today, "after concurrent sales")

	// 3. Two different payments of $10.00 at once on a $16.00 credit
	// invoice: one is taken, the other refused as an overpayment.
	cust, err := NewCustomerRepository(f.repos).Create(ctx, domain.Customer{WorkspaceID: f.ws.ID, Company: "Beta Cafe", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	credit, err := f.orders.Create(ctx, domain.Order{WorkspaceID: f.ws.ID, CustomerID: cust.ID, OrderDate: today, CreatedBy: actor,
		Status: domain.OrderStatusOpen, ClientToken: "race-credit-" + suffix, Items: []domain.OrderItem{{ProductID: mug.ID, Quantity: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	invoices := NewInvoiceRepository(f.repos)
	inv, err := invoices.Create(ctx, f.ws.ID, credit.ID, today, today.AddDate(0, 0, 30))
	if err != nil {
		t.Fatal(err)
	}
	errs = race(2, func(i int) error {
		_, err := invoices.AddPayment(ctx, f.ws.ID, inv.ID, domain.InvoicePayment{PaidOn: today, Amount: 10, Method: domain.PayCard,
			RequestKey: fmt.Sprintf("race-pay-%s-%d", suffix, i)}, f.ws.CreatedBy)
		return err
	})
	if succeeded(errs) != 1 {
		t.Errorf("two $10.00 payments on a $16.00 invoice: %v, want exactly one taken", errs)
	}
	for _, err := range errs {
		if err != nil && !errors.Is(err, ErrOverpayment) {
			t.Errorf("refused payment: %v, want ErrOverpayment", err)
		}
	}
	f.checkEvent(t, f.ws, today, "after racing payments")

	// 4. The last unit of one sale refunded twice at once: one refund.
	one, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: today, CreatedBy: actor,
		Status: domain.OrderStatusOpen, WalkIn: true, ClientToken: "race-one-" + suffix, Items: []domain.OrderItem{{ProductID: mug.ID, Quantity: 1}}},
		[]domain.InvoicePayment{{Amount: 8, Method: domain.PayCash}}, f.ws.CreatedBy, today)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.orders.Get(ctx, f.ws.ID, one.ID)
	if err != nil {
		t.Fatal(err)
	}
	quotes := make([]domain.SaleReversal, 2)
	for i := range quotes {
		r := domain.SaleReversal{Token: fmt.Sprintf("race-ref-%s-%d", suffix, i), Kind: domain.SaleRefund, Date: today, Reason: "Race",
			Quote: true, Items: map[int]domain.ReturnItem{got.Items[0].ID: {Quantity: 1, Restock: true}}}
		q, err := f.orders.ReverseSale(ctx, f.ws.ID, one.ID, actor, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Quote, r.Confirmation = false, q.Confirmation
		quotes[i] = r
	}
	errs = race(2, func(i int) error { _, err := f.orders.ReverseSale(ctx, f.ws.ID, one.ID, actor, quotes[i]); return err })
	if succeeded(errs) != 1 {
		t.Errorf("two refunds of the last unit: %v, want exactly one", errs)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM sale_reversals WHERE order_id = $1`, one.ID); n != 1 {
		t.Errorf("refunds recorded for the one-unit sale: %d, want 1", n)
	}
	f.checkEvent(t, f.ws, today, "after racing refunds")

	// 5. A $100.00 supplier bill and two different $60.00 checks at once:
	// one is paid, the other refused, so the bill is never overpaid.
	billKey := "race-bill-" + suffix
	if _, err := accounting.PostReceipt(ctx, pool, accounting.Receipt{WorkspaceID: ws, Key: billKey, Date: today, Vendor: "Valley Wholesale",
		TotalCents: 10000, Splits: []accounting.Split{{AccountID: inventory, Cents: 10000}}}, owner); err != nil {
		t.Fatal(err)
	}
	errs = race(2, func(i int) error {
		_, err := accounting.PayBills(ctx, pool, accounting.VendorPayment{WorkspaceID: ws, Ref: fmt.Sprintf("race-chk-%s-%d", suffix, i), Date: today,
			PaymentAccountID: checking, Bills: []accounting.BillAmount{{BillKey: billKey, Cents: 6000}}}, owner)
		return err
	})
	if succeeded(errs) != 1 {
		t.Errorf("two $60.00 checks on a $100.00 bill: %v, want exactly one paid", errs)
	}
	for _, err := range errs {
		if err != nil && !errors.Is(err, accounting.ErrOverpayment) {
			t.Errorf("refused check: %v, want ErrOverpayment", err)
		}
	}
	f.checkEvent(t, f.ws, today, "after racing checks")

	// 6. Interruption: once the books are closed through today, a sale is
	// refused whole. Nothing of it is saved.
	ordersBefore := f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, f.ws.ID)
	invoicesBefore := f.count(t, `SELECT COUNT(*) FROM invoices WHERE workspace_id = $1`, f.ws.ID)
	journalsBefore := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, f.ws.ID)
	stockBefore := stock()
	if err := accounting.CloseBooks(ctx, pool, ws, owner, today); err != nil {
		t.Fatal(err)
	}
	if err := sale("race-closed-"+suffix, 1); err == nil {
		t.Fatal("a sale into a closed period was accepted")
	}
	if n := f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, f.ws.ID); n != ordersBefore {
		t.Errorf("refused sale left an order: %d orders, was %d", n, ordersBefore)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM invoices WHERE workspace_id = $1`, f.ws.ID); n != invoicesBefore {
		t.Errorf("refused sale left an invoice: %d invoices, was %d", n, invoicesBefore)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, f.ws.ID); n != journalsBefore {
		t.Errorf("refused sale left a journal: %d journals, was %d", n, journalsBefore)
	}
	if stock() != stockBefore {
		t.Errorf("refused sale moved stock: %d, was %d", stock(), stockBefore)
	}

	// 7. Every control account ties to its documents.
	//   12 + 1 mugs sold for cash, 1 refunded: cash 8 x 12 = 96.00
	//   credit sale 16.00 with 10.00 collected: card 10.00, receivable 6.00
	//   sales 96.00 + 16.00 = 112.00; cost 14 mugs x 5.00 = 70.00
	//   bill 100.00 with 60.00 paid: payables 40.00, checking 5,000 - 60
	want := map[string]int64{"1100": 9600, "1141": 1000, "1150": 600, "1110": 494000, "2100": 4000, "4090": 11200, "5100": 7000}
	for code, cents := range want {
		if got := f.codeBalance(t, f.ws.ID, code); got != cents {
			t.Errorf("account %s: %d cents, want %d", code, got, cents)
		}
	}
	var invoiceOpen, paidCents int64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(round((amount - amount_paid) * 100)), 0)::bigint FROM invoices WHERE workspace_id = $1 AND status <> 'void'`, f.ws.ID).Scan(&invoiceOpen); err != nil {
		t.Fatal(err)
	}
	if ar := f.codeBalance(t, f.ws.ID, "1150"); ar != invoiceOpen {
		t.Errorf("receivables %d cents, open invoices %d", ar, invoiceOpen)
	}
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM((amount * 100)::bigint), 0)::bigint FROM invoice_payments WHERE workspace_id = $1 AND method <> 'cash'`, f.ws.ID).Scan(&paidCents); err != nil {
		t.Fatal(err)
	}
	if card := f.codeBalance(t, f.ws.ID, "1141"); card != paidCents {
		t.Errorf("card clearing %d cents, card payments recorded %d", card, paidCents)
	}
	open, err := accounting.OpenBills(ctx, pool, ws, today)
	if err != nil {
		t.Fatal(err)
	}
	var openBills int64
	for _, b := range open {
		openBills += b.OpenCents
	}
	if ap := f.codeBalance(t, f.ws.ID, "2100"); openBills != ap {
		t.Errorf("open bills %d cents, accounts payable %d", openBills, ap)
	}
	// 100 - 12 sold - 2 on credit - 1 sold + 1 back = 86.
	if stock() != 86 {
		t.Errorf("mugs on hand %d, want 86", stock())
	}
	if n := f.count(t, `SELECT COUNT(*) FROM products p WHERE p.id = $1 AND p.stock_quantity <> COALESCE((SELECT SUM(change) FROM stock_movements m WHERE m.product_id = p.id), 0)`, mug.ID); n != 0 {
		t.Errorf("mug stock does not equal the sum of its movements (opening 100 included)")
	}
	f.checkEvent(t, f.ws, today, "after close")
}
