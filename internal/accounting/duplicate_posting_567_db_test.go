package accounting_test

// #567 duplicate-posting audit, books side: a bill, its settlement, a
// vendor credit and a vendor payment reversal each post one journal (and
// one set of bill allocations) when the same approval arrives several
// times at once. PostEntry's own race is TestPostReplayAndImmutability and
// PayBills' is TestOnePaymentAcrossBills. Skipped without
// TEST_DATABASE_URL; run with -race.

import (
	"context"
	"sync"
	"testing"

	"aumkeeper/internal/accounting"

	"github.com/jackc/pgx/v5/pgxpool"
)

// raceSame runs fn from n goroutines released together; it returns each
// result and how many posted something new.
func raceSame(n int, fn func() (accounting.Posted, error)) (errs []error, fresh int) {
	errs = make([]error, n)
	posted := make([]accounting.Posted, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			posted[i], errs[i] = fn()
		}()
	}
	close(start)
	wg.Wait()
	for i := range n {
		if errs[i] == nil && !posted[i].Replayed {
			fresh++
		}
	}
	return errs, fresh
}

func journalCount(t *testing.T, pool *pgxpool.Pool, ws int64, source string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2`,
		ws, source).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func allocationCount(t *testing.T, pool *pgxpool.Pool, ws int64, kind string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM accounting_bill_allocations WHERE workspace_id = $1 AND kind = $2`,
		ws, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDuplicatePostingPayablesRace(t *testing.T) {
	pool := booksPool(t, "books_dup567")
	ctx := context.Background()
	a := newBook(t, pool, "dup567")
	owner := int64(a.owner.ID)
	const n = 8
	once := func(what string, errs []error, fresh int, source string) {
		t.Helper()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("%s attempt %d: %v", what, i, err)
			}
		}
		if fresh != 1 || journalCount(t, pool, a.ws, source) != 1 {
			t.Fatalf("%s sent %d times at once: %d posted, %d journals for %s; want 1 and 1",
				what, n, fresh, journalCount(t, pool, a.ws, source), source)
		}
	}

	// Two unpaid bills, each scanned eight times at once.
	for _, key := range []string{"power-567", "stock-567"} {
		r := accounting.Receipt{WorkspaceID: a.ws, Key: key, Date: receiptDay, Vendor: "Valley Wholesale", TotalCents: 10_000,
			Splits: []accounting.Split{{AccountID: a.id("6160"), Cents: 10_000}}}
		errs, fresh := raceSame(n, func() (accounting.Posted, error) { return accounting.PostReceipt(ctx, pool, r, owner) })
		once("bill "+key, errs, fresh, "receipt:"+key)
	}
	if got := balance(t, pool, a.ws, a.id("2100")); got != -20_000 {
		t.Fatalf("payables %d after two $100 bills, want -20000", got)
	}

	// Settling the first bill.
	errs, fresh := raceSame(n, func() (accounting.Posted, error) {
		return accounting.SettleBill(ctx, pool, a.ws, "power-567", a.id("1110"), receiptDay.AddDate(0, 0, 1), owner)
	})
	once("settlement", errs, fresh, "bill-paid:power-567")

	// A $20 credit and a $30 payment on the second bill, then the payment
	// reversed.
	errs, fresh = raceSame(n, func() (accounting.Posted, error) {
		return accounting.ApplyVendorCredit(ctx, pool, accounting.VendorCredit{WorkspaceID: a.ws, Ref: "cm-567", Date: receiptDay.AddDate(0, 0, 1),
			BillKey: "stock-567", AccountID: a.id("6160"), Cents: 2_000}, owner)
	})
	once("vendor credit", errs, fresh, "vendor-credit:cm-567")
	errs, fresh = raceSame(n, func() (accounting.Posted, error) {
		return accounting.PayBills(ctx, pool, accounting.VendorPayment{WorkspaceID: a.ws, Ref: "chk-567", Date: receiptDay.AddDate(0, 0, 1),
			PaymentAccountID: a.id("1110"), Bills: []accounting.BillAmount{{BillKey: "stock-567", Cents: 3_000}}}, owner)
	})
	once("vendor payment", errs, fresh, "vendor-payment:chk-567")
	errs, fresh = raceSame(n, func() (accounting.Posted, error) {
		return accounting.ReverseVendorPayment(ctx, pool, a.ws, "chk-567", receiptDay.AddDate(0, 0, 2), owner)
	})
	once("payment reversal", errs, fresh, "vendor-payment-reversal:chk-567")

	// One allocation each: the settlement and the payment (kind payment),
	// the credit and the reversal.
	if c, p, r := allocationCount(t, pool, a.ws, "credit"), allocationCount(t, pool, a.ws, "payment"), allocationCount(t, pool, a.ws, "reversal"); c != 1 || p != 2 || r != 1 {
		t.Fatalf("allocations: %d credit, %d payment, %d reversal; want 1, 2 (settlement and payment) and 1", c, p, r)
	}
	open, total := openBills(t, pool, a.ws, receiptDay.AddDate(0, 0, 2))
	if open["stock-567"] != 8_000 || total != 8_000 {
		t.Fatalf("open bills %v (total %d): want $80 left on stock-567 after a $20 credit and a reversed payment", open, total)
	}
	if got := balance(t, pool, a.ws, a.id("2100")); got != -8_000 {
		t.Fatalf("payables %d, want -8000", got)
	}
	if got := balance(t, pool, a.ws, a.id("1110")); got != -10_000 {
		t.Fatalf("checking %d, want -10000: one settlement, the payment and its reversal", got)
	}
}
