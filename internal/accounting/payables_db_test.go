package accounting_test

// Books 09 (#580) against a real database: part payments and vendor
// credits leave the right amount open on a bill; one payment spreads
// across bills; nothing can be applied beyond what is owed, even by two
// approvals at once; a payment can be reversed; and the open bills add up
// to accounts payable at any cutoff date. Only owners and admins of the
// business can do any of it.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// openBills is what is owed per bill key as of a date, and the total.
func openBills(t *testing.T, pool *pgxpool.Pool, ws int64, asOf time.Time) (map[string]int64, int64) {
	t.Helper()
	list, err := accounting.OpenBills(context.Background(), pool, ws, asOf)
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]int64{}
	var total int64
	for _, b := range list {
		if b.OpenCents != b.BilledCents-b.PaidCents-b.CreditCents {
			t.Errorf("bill %s: open %d is not billed %d - paid %d - credits %d", b.Key, b.OpenCents, b.BilledCents, b.PaidCents, b.CreditCents)
		}
		byKey[b.Key] = b.OpenCents
		total += b.OpenCents
	}
	return byKey, total
}

// payablesAt is the credit balance of an account from posted journals
// dated on or before asOf.
func payablesAt(t *testing.T, pool *pgxpool.Pool, ws, account int64, asOf time.Time) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(context.Background(), `
		SELECT COALESCE(SUM(l.credit_cents - l.debit_cents), 0)::bigint FROM accounting_lines l
		JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
		WHERE l.workspace_id = $1 AND l.account_id = $2 AND j.posted AND j.entry_date <= $3`, ws, account, asOf).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func unpaidBill(t *testing.T, pool *pgxpool.Pool, b book, key string, account int64, cents int64) {
	t.Helper()
	_, err := accounting.PostReceipt(context.Background(), pool, accounting.Receipt{
		WorkspaceID: b.ws, Key: key, Date: receiptDay, Vendor: "Valley Wholesale", TotalCents: cents,
		Splits: []accounting.Split{{AccountID: account, Cents: cents}}}, int64(b.owner.ID))
	if err != nil {
		t.Fatal(err)
	}
}

// Acceptance 1: settle $600 against $1,000 and $400 is open; apply a $50
// credit and $350 is due.
func TestPartPaymentAndVendorCredit(t *testing.T) {
	pool := booksPool(t, "books_vendor_pay")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	owner := int64(a.owner.ID)
	later := receiptDay.AddDate(0, 0, 3)

	unpaidBill(t, pool, a, "inv-1001", a.id("1160"), 100000)
	if open, _ := openBills(t, pool, a.ws, later); open["inv-1001"] != 100000 {
		t.Fatalf("open before any payment: %v", open)
	}

	pay := accounting.VendorPayment{WorkspaceID: a.ws, Ref: "chk-101", Date: later, PaymentAccountID: a.id("1110"),
		Bills: []accounting.BillAmount{{BillKey: "inv-1001", Cents: 60000}}}
	paid, err := accounting.PayBills(ctx, pool, pay, owner)
	if err != nil || paid.Replayed {
		t.Fatalf("pay $600: %+v, %v", paid, err)
	}
	if open, _ := openBills(t, pool, a.ws, later); open["inv-1001"] != 40000 {
		t.Errorf("open after $600 of $1,000: %v, want 40000", open)
	}
	if got := balance(t, pool, a.ws, a.id("1110")); got != -60000 {
		t.Errorf("checking %d, want -60000", got)
	}

	credit := accounting.VendorCredit{WorkspaceID: a.ws, Ref: "cm-17", Date: later, BillKey: "inv-1001", Cents: 5000, AccountID: a.id("1160")}
	credited, err := accounting.ApplyVendorCredit(ctx, pool, credit, owner)
	if err != nil || credited.Replayed {
		t.Fatalf("credit $50: %+v, %v", credited, err)
	}
	if open, _ := openBills(t, pool, a.ws, later); open["inv-1001"] != 35000 {
		t.Errorf("open after a $50 credit: %v, want 35000", open)
	}
	if got := balance(t, pool, a.ws, a.id("2100")); got != -35000 {
		t.Errorf("payables %d, want -35000", got)
	}
	if got := balance(t, pool, a.ws, a.id("1110")); got != -60000 {
		t.Errorf("a credit moved checking to %d", got)
	}
	if got := balance(t, pool, a.ws, a.id("1160")); got != 95000 {
		t.Errorf("inventory %d, want 95000 (the bill once, less the credit)", got)
	}

	// The same payment and credit again post nothing new.
	if again, err := accounting.PayBills(ctx, pool, pay, owner); err != nil || !again.Replayed || again.JournalID != paid.JournalID {
		t.Errorf("payment retried: %+v, %v", again, err)
	}
	if again, err := accounting.ApplyVendorCredit(ctx, pool, credit, owner); err != nil || !again.Replayed || again.JournalID != credited.JournalID {
		t.Errorf("credit retried: %+v, %v", again, err)
	}
	// The same reference for another amount is refused.
	other := pay
	other.Bills = []accounting.BillAmount{{BillKey: "inv-1001", Cents: 100}}
	if _, err := accounting.PayBills(ctx, pool, other, owner); !errors.Is(err, accounting.ErrReplayConflict) {
		t.Errorf("reference reused for another amount: %v", err)
	}

	// One cent more than is owed is refused, as a payment or a credit.
	over := accounting.VendorPayment{WorkspaceID: a.ws, Ref: "chk-102", Date: later, PaymentAccountID: a.id("1110"),
		Bills: []accounting.BillAmount{{BillKey: "inv-1001", Cents: 35001}}}
	if _, err := accounting.PayBills(ctx, pool, over, owner); !errors.Is(err, accounting.ErrOverpayment) {
		t.Errorf("overpayment: %v", err)
	}
	overCredit := credit
	overCredit.Ref, overCredit.Cents = "cm-18", 35001
	if _, err := accounting.ApplyVendorCredit(ctx, pool, overCredit, owner); !errors.Is(err, accounting.ErrOverpayment) {
		t.Errorf("credit above what is owed: %v", err)
	}
	// Nothing is applied on a day before the bill's own date.
	early := over
	early.Ref, early.Date = "chk-103", receiptDay.AddDate(0, 0, -1)
	early.Bills = []accounting.BillAmount{{BillKey: "inv-1001", Cents: 100}}
	if _, err := accounting.PayBills(ctx, pool, early, owner); !errors.Is(err, accounting.ErrInvalidJournal) || !errors.Is(err, accounting.ErrBeforeBill) {
		t.Errorf("payment dated before its bill: %v", err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, a.ws); n != 3 {
		t.Errorf("%d journals, want 3 (bill, payment, credit)", n)
	}
	if open, _ := openBills(t, pool, a.ws, later); open["inv-1001"] != 35000 {
		t.Errorf("refused requests changed what is owed: %v", open)
	}

	// Settling the bill pays the $350 left, not the $1,000 billed.
	settled, err := accounting.SettleBill(ctx, pool, a.ws, "inv-1001", a.id("1110"), later, owner)
	if err != nil || settled.Replayed {
		t.Fatalf("settle the rest: %+v, %v", settled, err)
	}
	if got := balance(t, pool, a.ws, a.id("1110")); got != -95000 {
		t.Errorf("checking %d after settling, want -95000", got)
	}
	if got := balance(t, pool, a.ws, a.id("2100")); got != 0 {
		t.Errorf("payables %d after settling, want 0", got)
	}
	if open, total := openBills(t, pool, a.ws, later); len(open) != 0 || total != 0 {
		t.Errorf("open bills after settling: %v", open)
	}
	if again, err := accounting.SettleBill(ctx, pool, a.ws, "inv-1001", a.id("1110"), later, owner); err != nil || !again.Replayed || again.JournalID != settled.JournalID {
		t.Errorf("settle twice: %+v, %v", again, err)
	}
	last := over
	last.Ref, last.Bills = "chk-104", []accounting.BillAmount{{BillKey: "inv-1001", Cents: 1}}
	if _, err := accounting.PayBills(ctx, pool, last, owner); !errors.Is(err, accounting.ErrOverpayment) {
		t.Errorf("one cent to a settled bill: %v", err)
	}
	if got := balance(t, pool, a.ws, a.id("1160")); got != 95000 {
		t.Errorf("inventory %d after payments: the purchase was repeated", got)
	}

	// A bill paid in full by part payments has nothing left to settle.
	unpaidBill(t, pool, a, "inv-1002", a.id("6260"), 2500)
	full := accounting.VendorPayment{WorkspaceID: a.ws, Ref: "chk-105", Date: later, PaymentAccountID: a.id("1110"),
		Bills: []accounting.BillAmount{{BillKey: "inv-1002", Cents: 2500}}}
	if _, err := accounting.PayBills(ctx, pool, full, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.SettleBill(ctx, pool, a.ws, "inv-1002", a.id("1110"), later, owner); !errors.Is(err, accounting.ErrNothingDue) {
		t.Errorf("settling a bill already paid: %v", err)
	}

	// Allocations cannot be edited, and they go with the business.
	if _, err := pool.Exec(ctx, `UPDATE accounting_bill_allocations SET cents = 1 WHERE workspace_id = $1`, a.ws); err == nil {
		t.Error("an allocation was edited")
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_bill_allocations WHERE workspace_id = $1`, a.ws); n != 4 {
		t.Errorf("%d allocations, want 4 (payment, credit, settlement, payment)", n)
	}
	if err := repository.DeleteWorkspace(ctx, repository.New(pool), int(a.ws), "owner@shop-a.example"); err != nil {
		t.Fatalf("delete the business: %v", err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_bill_allocations`); n != 0 {
		t.Errorf("%d allocations left after the business was deleted", n)
	}
}

// Acceptance 2 and 3: one payment across two bills; approvals at the same
// time; a reversal; and open bills equal to payables at every cutoff.
func TestOnePaymentAcrossBills(t *testing.T) {
	pool := booksPool(t, "books_vendor_alloc")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	owner := int64(a.owner.ID)
	day := func(n int) time.Time { return receiptDay.AddDate(0, 0, n) }

	unpaidBill(t, pool, a, "power-12", a.id("6160"), 30000)
	unpaidBill(t, pool, a, "rent-12", a.id("6150"), 50000)

	// $500 from checking: all $300 of the power bill, $200 of the rent.
	pay := accounting.VendorPayment{WorkspaceID: a.ws, Ref: "ach-7", Date: day(2), PaymentAccountID: a.id("1110"),
		Bills: []accounting.BillAmount{{BillKey: "power-12", Cents: 30000}, {BillKey: "rent-12", Cents: 20000}}}
	paid, err := accounting.PayBills(ctx, pool, pay, owner)
	if err != nil || paid.Replayed {
		t.Fatalf("pay two bills: %+v, %v", paid, err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_lines WHERE journal_id = $1 AND credit_cents = 50000 AND account_id = $2`, paid.JournalID, a.id("1110")); n != 1 {
		t.Errorf("checking credited $500 in %d lines, want once", n)
	}
	if open, total := openBills(t, pool, a.ws, day(2)); len(open) != 1 || open["rent-12"] != 30000 || total != 30000 {
		t.Errorf("open after the payment: %v", open)
	}
	// The same payment again posts nothing. The same amounts the other
	// way round have the same journal lines, and are still refused.
	if again, err := accounting.PayBills(ctx, pool, pay, owner); err != nil || !again.Replayed || again.JournalID != paid.JournalID {
		t.Errorf("payment retried: %+v, %v", again, err)
	}
	unpaidBill(t, pool, a, "water-12", a.id("6170"), 30000)
	swapped := pay
	swapped.Bills = []accounting.BillAmount{{BillKey: "water-12", Cents: 30000}, {BillKey: "rent-12", Cents: 20000}}
	if _, err := accounting.PayBills(ctx, pool, swapped, owner); !errors.Is(err, accounting.ErrReplayConflict) {
		t.Errorf("reference reused for another bill of the same amount: %v", err)
	}
	if open, _ := openBills(t, pool, a.ws, day(2)); open["water-12"] != 30000 || open["rent-12"] != 30000 {
		t.Errorf("open after refused replays: %v", open)
	}

	// Eight approvals at once, each paying the $300 left on the rent
	// under its own reference: one is posted, seven are refused.
	var wg sync.WaitGroup
	results := make([]error, 8)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, results[i] = accounting.PayBills(ctx, pool, accounting.VendorPayment{
				WorkspaceID: a.ws, Ref: fmt.Sprintf("race-%d", i), Date: day(3), PaymentAccountID: a.id("1110"),
				Bills: []accounting.BillAmount{{BillKey: "rent-12", Cents: 30000}}}, owner)
		}()
	}
	wg.Wait()
	won := 0
	for i, err := range results {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, accounting.ErrOverpayment):
			t.Errorf("approval %d: %v", i, err)
		}
	}
	if won != 1 {
		t.Errorf("%d of 8 approvals paid the same $300, want 1", won)
	}
	// And eight at once under one reference post one payment.
	results = make([]error, 8)
	replays := make([]bool, 8)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var p accounting.Posted
			p, results[i] = accounting.PayBills(ctx, pool, accounting.VendorPayment{
				WorkspaceID: a.ws, Ref: "ach-8", Date: day(3), PaymentAccountID: a.id("1110"),
				Bills: []accounting.BillAmount{{BillKey: "water-12", Cents: 10000}}}, owner)
			replays[i] = p.Replayed
		}()
	}
	wg.Wait()
	fresh := 0
	for i, err := range results {
		if err != nil {
			t.Errorf("same payment, approval %d: %v", i, err)
		} else if !replays[i] {
			fresh++
		}
	}
	if fresh != 1 {
		t.Errorf("%d of 8 identical approvals posted, want 1", fresh)
	}
	if got := balance(t, pool, a.ws, a.id("6150")); got != 50000 {
		t.Errorf("rent expense %d, want 50000: payments must not repeat the expense", got)
	}
	if got := balance(t, pool, a.ws, a.id("1110")); got != -90000 {
		t.Errorf("checking %d, want -90000 ($500 + $300 + $100)", got)
	}

	// The $500 payment bounces: a linked reversal, and both bills owe
	// again what it had paid.
	if _, err := accounting.ReverseVendorPayment(ctx, pool, a.ws, "ach-7", day(1), owner); !errors.Is(err, accounting.ErrInvalidJournal) {
		t.Errorf("reversal dated before the payment: %v", err)
	}
	rev, err := accounting.ReverseVendorPayment(ctx, pool, a.ws, "ach-7", day(5), owner)
	if err != nil || rev.Replayed {
		t.Fatalf("reverse: %+v, %v", rev, err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE id = $1 AND reverses_journal_id = $2`, rev.JournalID, paid.JournalID); n != 1 {
		t.Error("the reversal is not linked to the payment it reverses")
	}
	if again, err := accounting.ReverseVendorPayment(ctx, pool, a.ws, "ach-7", day(5), owner); err != nil || !again.Replayed || again.JournalID != rev.JournalID {
		t.Errorf("reverse twice: %+v, %v", again, err)
	}
	if _, err := accounting.ReverseVendorPayment(ctx, pool, a.ws, "no-such-payment", day(5), owner); !errors.Is(err, accounting.ErrNoPayment) {
		t.Errorf("reverse an unknown payment: %v", err)
	}
	if got := balance(t, pool, a.ws, a.id("1110")); got != -40000 {
		t.Errorf("checking %d after the reversal, want -40000", got)
	}
	if got := balance(t, pool, a.ws, a.id("6160")) + balance(t, pool, a.ws, a.id("6150")) + balance(t, pool, a.ws, a.id("6170")); got != 110000 {
		t.Errorf("expenses %d after the reversal, want 110000 (each bill once)", got)
	}

	// At every cutoff the open bills add up to accounts payable.
	want := []struct {
		day   int
		open  map[string]int64
		total int64
	}{
		{0, map[string]int64{"power-12": 30000, "rent-12": 50000, "water-12": 30000}, 110000},
		{2, map[string]int64{"rent-12": 30000, "water-12": 30000}, 60000},
		{3, map[string]int64{"water-12": 20000}, 20000},
		{5, map[string]int64{"power-12": 30000, "rent-12": 20000, "water-12": 20000}, 70000},
	}
	for _, w := range want {
		open, total := openBills(t, pool, a.ws, day(w.day))
		if total != w.total || len(open) != len(w.open) {
			t.Errorf("day %d: open %v (total %d), want %v", w.day, open, total, w.open)
		}
		for k, cents := range w.open {
			if open[k] != cents {
				t.Errorf("day %d: %s open %d, want %d", w.day, k, open[k], cents)
			}
		}
		if control := payablesAt(t, pool, a.ws, a.id("2100"), day(w.day)); control != total {
			t.Errorf("day %d: open bills %d, accounts payable %d", w.day, total, control)
		}
	}
}

// Only owners and admins of the business pay, credit and reverse, only
// against its own bills and accounts.
func TestVendorPaymentBoundaries(t *testing.T) {
	pool := booksPool(t, "books_vendor_roles")
	ctx := context.Background()
	a, b := newBook(t, pool, "shop-a"), newBook(t, pool, "shop-b")
	owner := int64(a.owner.ID)
	member, err := repository.NewAccountRepository(repository.New(pool)).UpsertUser(ctx, "clerk@shop-a.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, a.ws, member.ID); err != nil {
		t.Fatal(err)
	}
	unpaidBill(t, pool, a, "inv-1", a.id("6260"), 10000)
	if _, err := accounting.PostReceipt(ctx, pool, accounting.Receipt{WorkspaceID: a.ws, Key: "paid-at-till", Date: receiptDay, TotalCents: 500,
		Splits: []accounting.Split{{AccountID: a.id("6260"), Cents: 500}}, Paid: true, PaymentAccountID: a.id("1100")}, owner); err != nil {
		t.Fatal(err)
	}
	good := accounting.VendorPayment{WorkspaceID: a.ws, Ref: "chk-1", Date: receiptDay, PaymentAccountID: a.id("1110"),
		Bills: []accounting.BillAmount{{BillKey: "inv-1", Cents: 4000}}}
	if _, err := accounting.PayBills(ctx, pool, good, owner); err != nil {
		t.Fatal(err)
	}
	pay := func(ref string, ws, from int64, bills ...accounting.BillAmount) accounting.VendorPayment {
		return accounting.VendorPayment{WorkspaceID: ws, Ref: ref, Date: receiptDay, PaymentAccountID: from, Bills: bills}
	}
	inv1 := accounting.BillAmount{BillKey: "inv-1", Cents: 1000}
	credit := accounting.VendorCredit{WorkspaceID: a.ws, Ref: "cm-1", Date: receiptDay, BillKey: "inv-1", Cents: 1000, AccountID: a.id("6260")}

	for name, user := range map[string]int64{"a member": int64(member.ID), "another shop's owner": int64(b.owner.ID)} {
		if _, err := accounting.PayBills(ctx, pool, pay("denied", a.ws, a.id("1110"), inv1), user); !errors.Is(err, accounting.ErrNotApprover) {
			t.Errorf("%s paid a bill: %v", name, err)
		}
		if _, err := accounting.ApplyVendorCredit(ctx, pool, credit, user); !errors.Is(err, accounting.ErrNotApprover) {
			t.Errorf("%s applied a credit: %v", name, err)
		}
		if _, err := accounting.ReverseVendorPayment(ctx, pool, a.ws, "chk-1", receiptDay, user); !errors.Is(err, accounting.ErrNotApprover) {
			t.Errorf("%s reversed a payment: %v", name, err)
		}
	}
	// Shop B's owner, in shop B, cannot reach shop A's bill or payment.
	if _, err := accounting.PayBills(ctx, pool, pay("b-pays-a", b.ws, b.id("1110"), inv1), int64(b.owner.ID)); !errors.Is(err, accounting.ErrNoBill) {
		t.Errorf("shop B paid shop A's bill: %v", err)
	}
	if _, err := accounting.ReverseVendorPayment(ctx, pool, b.ws, "chk-1", receiptDay, int64(b.owner.ID)); !errors.Is(err, accounting.ErrNoPayment) {
		t.Errorf("shop B reversed shop A's payment: %v", err)
	}
	if list, err := accounting.OpenBills(ctx, pool, b.ws, receiptDay); err != nil || len(list) != 0 {
		t.Errorf("shop B sees open bills: %v, %v", list, err)
	}
	refused := map[string]struct {
		p    accounting.VendorPayment
		want error
	}{
		"from another shop's account": {pay("x1", a.ws, b.id("1110"), inv1), accounting.ErrAccount},
		"from an expense account":     {pay("x2", a.ws, a.id("6150"), inv1), accounting.ErrReceiptAccount},
		"from payables":               {pay("x3", a.ws, a.id("2100"), inv1), accounting.ErrReceiptAccount},
		"a receipt paid at the till":  {pay("x4", a.ws, a.id("1110"), accounting.BillAmount{BillKey: "paid-at-till", Cents: 100}), accounting.ErrNoBill},
		"an unknown bill":             {pay("x5", a.ws, a.id("1110"), accounting.BillAmount{BillKey: "nope", Cents: 100}), accounting.ErrNoBill},
		"one bill twice":              {pay("x6", a.ws, a.id("1110"), inv1, inv1), accounting.ErrInvalidJournal},
		"no bills":                    {pay("x7", a.ws, a.id("1110")), accounting.ErrInvalidJournal},
		"a zero amount":               {pay("x8", a.ws, a.id("1110"), accounting.BillAmount{BillKey: "inv-1"}), accounting.ErrInvalidJournal},
		"no reference":                {pay("", a.ws, a.id("1110"), inv1), accounting.ErrInvalidJournal},
	}
	for name, c := range refused {
		if _, err := accounting.PayBills(ctx, pool, c.p, owner); !errors.Is(err, c.want) {
			t.Errorf("payment %s: %v", name, err)
		}
	}
	toIncome, toPayables, toB := credit, credit, credit
	toIncome.AccountID, toPayables.AccountID, toB.AccountID = a.id("4100"), a.id("2100"), b.id("6260")
	if _, err := accounting.ApplyVendorCredit(ctx, pool, toIncome, owner); !errors.Is(err, accounting.ErrReceiptAccount) {
		t.Errorf("credit to revenue: %v", err)
	}
	if _, err := accounting.ApplyVendorCredit(ctx, pool, toPayables, owner); !errors.Is(err, accounting.ErrReceiptAccount) {
		t.Errorf("credit to payables: %v", err)
	}
	if _, err := accounting.ApplyVendorCredit(ctx, pool, toB, owner); !errors.Is(err, accounting.ErrAccount) {
		t.Errorf("credit to another shop's account: %v", err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals`); n != 3 {
		t.Errorf("%d journals after refused requests, want 3 (bill, receipt, payment)", n)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_bill_allocations`); n != 1 {
		t.Errorf("%d allocations after refused requests, want 1", n)
	}
	if open, _ := openBills(t, pool, a.ws, receiptDay); open["inv-1"] != 6000 {
		t.Errorf("open after refused requests: %v, want 6000", open)
	}
}

// A payment, credit or settlement dated before a payment that was
// reversed later must fit at every date in between, when that payment
// still stood: no bill may owe less than nothing, or more than it was
// billed, at any cutoff.
func TestBackdatedCreditAfterReversal(t *testing.T) {
	pool := booksPool(t, "books_vendor_backdated")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	owner := int64(a.owner.ID)
	day := func(n int) time.Time { return receiptDay.AddDate(0, 0, n) }
	consistent := func(when string) {
		t.Helper()
		for n := 0; n <= 6; n++ {
			list, err := accounting.OpenBills(ctx, pool, a.ws, day(n))
			if err != nil {
				t.Fatal(err)
			}
			var total int64
			for _, b := range list {
				if b.OpenCents < 0 || b.OpenCents > b.BilledCents {
					t.Errorf("%s: bill %s owes %d of %d as of day %d", when, b.Key, b.OpenCents, b.BilledCents, n)
				}
				total += b.OpenCents
			}
			if p := payablesAt(t, pool, a.ws, a.id("2100"), day(n)); p != total {
				t.Errorf("%s: open bills %d, payables %d as of day %d", when, total, p, n)
			}
		}
	}

	// Bill $1,000 on day 0; paid in full on day 2; reversed on day 3.
	unpaidBill(t, pool, a, "inv-2001", a.id("1160"), 100000)
	pay := accounting.VendorPayment{WorkspaceID: a.ws, Ref: "chk-201", Date: day(2), PaymentAccountID: a.id("1110"),
		Bills: []accounting.BillAmount{{BillKey: "inv-2001", Cents: 100000}}}
	if _, err := accounting.PayBills(ctx, pool, pay, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.ReverseVendorPayment(ctx, pool, a.ws, "chk-201", day(3), owner); err != nil {
		t.Fatal(err)
	}

	// A $1,000 credit dated day 1 would leave -$1,000 open on day 2.
	credit := accounting.VendorCredit{WorkspaceID: a.ws, Ref: "cm-201", Date: day(1), BillKey: "inv-2001", Cents: 100000, AccountID: a.id("1160")}
	if _, err := accounting.ApplyVendorCredit(ctx, pool, credit, owner); !errors.Is(err, accounting.ErrOverpayment) {
		t.Errorf("backdated credit across a reversed payment: %v", err)
	}
	// So would a $1,000 payment, or settling the bill, dated day 1.
	early := accounting.VendorPayment{WorkspaceID: a.ws, Ref: "chk-202", Date: day(1), PaymentAccountID: a.id("1110"),
		Bills: []accounting.BillAmount{{BillKey: "inv-2001", Cents: 100000}}}
	if _, err := accounting.PayBills(ctx, pool, early, owner); !errors.Is(err, accounting.ErrOverpayment) {
		t.Errorf("backdated payment across a reversed payment: %v", err)
	}
	if _, err := accounting.SettleBill(ctx, pool, a.ws, "inv-2001", a.id("1110"), day(1), owner); !errors.Is(err, accounting.ErrOverpayment) {
		t.Errorf("backdated settlement across a reversed payment: %v", err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, a.ws); n != 3 {
		t.Errorf("%d journals, want 3 (bill, payment, reversal)", n)
	}
	consistent("after refusals")

	// Dated on the reversal or later, the whole credit fits.
	credit.Date = day(3)
	if _, err := accounting.ApplyVendorCredit(ctx, pool, credit, owner); err != nil {
		t.Fatalf("credit dated on the reversal: %v", err)
	}
	if open, _ := openBills(t, pool, a.ws, day(6)); len(open) != 0 {
		t.Errorf("open after the credit: %v", open)
	}
	consistent("after the credit")

	// A second bill: a credit dated day 1 may still take what the
	// reversed payment left owing on day 2, and no more.
	unpaidBill(t, pool, a, "inv-2002", a.id("1160"), 100000)
	part := accounting.VendorPayment{WorkspaceID: a.ws, Ref: "chk-203", Date: day(2), PaymentAccountID: a.id("1110"),
		Bills: []accounting.BillAmount{{BillKey: "inv-2002", Cents: 60000}}}
	if _, err := accounting.PayBills(ctx, pool, part, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.ReverseVendorPayment(ctx, pool, a.ws, "chk-203", day(3), owner); err != nil {
		t.Fatal(err)
	}
	small := accounting.VendorCredit{WorkspaceID: a.ws, Ref: "cm-202", Date: day(1), BillKey: "inv-2002", Cents: 40001, AccountID: a.id("1160")}
	if _, err := accounting.ApplyVendorCredit(ctx, pool, small, owner); !errors.Is(err, accounting.ErrOverpayment) {
		t.Errorf("backdated credit one cent too large: %v", err)
	}
	small.Cents = 40000
	if _, err := accounting.ApplyVendorCredit(ctx, pool, small, owner); err != nil {
		t.Fatalf("backdated credit that fits: %v", err)
	}
	if open, _ := openBills(t, pool, a.ws, day(2)); open["inv-2002"] != 0 {
		t.Errorf("open on day 2: %v, want inv-2002 paid off", open)
	}
	if open, _ := openBills(t, pool, a.ws, day(6)); open["inv-2002"] != 60000 {
		t.Errorf("open on day 6: %v, want 60000", open)
	}
	consistent("after the part credit")
}
