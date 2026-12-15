package accounting_test

// Books 04 (#576) against a real database: split receipts post once, to
// the right accounts, with no gap; unpaid bills go to payables and are
// settled without repeating the expense; only owners and admins of the
// business can record them.

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

var receiptDay = time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

// balance is an account's debit-minus-credit total over posted journals.
func balance(t *testing.T, pool *pgxpool.Pool, ws, account int64) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(context.Background(), `
		SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint FROM accounting_lines l
		JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
		WHERE l.workspace_id = $1 AND l.account_id = $2 AND j.posted`, ws, account).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// operatingExpense is the debit total to operating expense accounts
// (group 6) in one journal.
func operatingExpense(t *testing.T, pool *pgxpool.Pool, ws, journal int64) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(context.Background(), `
		SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint FROM accounting_lines l
		JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id
		WHERE l.workspace_id = $1 AND l.journal_id = $2 AND a.account_group = 6`, ws, journal).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSplitReceipt(t *testing.T) {
	pool := booksPool(t, "books_receipts")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	owner := int64(a.owner.ID)

	// $350 split into inventory $240, cleaning $60 and office supplies
	// $50, paid from checking.
	r := accounting.Receipt{WorkspaceID: a.ws, Key: "scan-0001", Date: receiptDay, Vendor: "Cash & Carry", TotalCents: 35000,
		Splits: []accounting.Split{
			{AccountID: a.id("1160"), Cents: 24000}, {AccountID: a.id("6270"), Cents: 6000}, {AccountID: a.id("6260"), Cents: 5000},
		}, Paid: true, PaymentAccountID: a.id("1110")}
	p, err := accounting.PostReceipt(ctx, pool, r, owner)
	if err != nil || p.Replayed {
		t.Fatalf("post: %+v, %v", p, err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_lines WHERE journal_id = $1 AND credit_cents > 0`, p.JournalID); n != 1 {
		t.Errorf("checking credited in %d lines, want once", n)
	}
	if got := balance(t, pool, a.ws, a.id("1110")); got != -35000 {
		t.Errorf("checking moved %d, want -35000", got)
	}
	if got := operatingExpense(t, pool, a.ws, p.JournalID); got != 11000 {
		t.Errorf("operating expense %d, want 11000 (inventory is not an expense)", got)
	}
	if got := balance(t, pool, a.ws, a.id("1160")); got != 24000 {
		t.Errorf("inventory %d, want 24000", got)
	}

	// A one-cent gap is refused, and nothing posts.
	gap := r
	gap.Key = "scan-0002"
	gap.TotalCents = 35001
	if _, err := accounting.PostReceipt(ctx, pool, gap, owner); !errors.Is(err, accounting.ErrAllocationGap) {
		t.Errorf("one-cent gap: %v", err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE source_key = 'receipt:scan-0002'`); n != 0 {
		t.Errorf("gap receipt posted %d journals", n)
	}

	// The same receipt again (a double scan, a retry) posts nothing new;
	// a different receipt under the same key is refused.
	again, err := accounting.PostReceipt(ctx, pool, r, owner)
	if err != nil || !again.Replayed || again.JournalID != p.JournalID {
		t.Errorf("duplicate receipt: %+v, %v", again, err)
	}
	changed := r
	changed.Splits = []accounting.Split{{AccountID: a.id("1160"), Cents: 25000}, {AccountID: a.id("6270"), Cents: 5000}, {AccountID: a.id("6260"), Cents: 5000}}
	if _, err := accounting.PostReceipt(ctx, pool, changed, owner); !errors.Is(err, accounting.ErrReplayConflict) {
		t.Errorf("changed receipt, same key: %v", err)
	}
	rent := accounting.Receipt{WorkspaceID: a.ws, Key: "rent:2026-12", Date: receiptDay, TotalCents: 180000,
		Splits: []accounting.Split{{AccountID: a.id("6150"), Cents: 180000}}, Paid: true, PaymentAccountID: a.id("1110")}
	for range 3 { // the recurring job retries
		if _, err := accounting.PostReceipt(ctx, pool, rent, owner); err != nil {
			t.Fatal(err)
		}
	}
	if got := balance(t, pool, a.ws, a.id("6150")); got != 180000 {
		t.Errorf("rent posted %d, want once (180000)", got)
	}

	// Owner draws and loan principal are not expenses.
	mixed := accounting.Receipt{WorkspaceID: a.ws, Key: "transfer-1", Date: receiptDay, TotalCents: 70000,
		Splits: []accounting.Split{{AccountID: a.id("3160"), Cents: 40000}, {AccountID: a.id("2220"), Cents: 30000}},
		Paid:   true, PaymentAccountID: a.id("1110")}
	pm, err := accounting.PostReceipt(ctx, pool, mixed, owner)
	if err != nil {
		t.Fatal(err)
	}
	if got := operatingExpense(t, pool, a.ws, pm.JournalID); got != 0 {
		t.Errorf("draws and principal counted %d as expense", got)
	}
}

func TestUnpaidBillAndSettlement(t *testing.T) {
	pool := booksPool(t, "books_bills")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	owner := int64(a.owner.ID)

	bill := accounting.Receipt{WorkspaceID: a.ws, Key: "power-2026-12", Date: receiptDay, Vendor: "City Power", TotalCents: 8420,
		Splits: []accounting.Split{{AccountID: a.id("6160"), Cents: 8420}}}
	if _, err := accounting.PostReceipt(ctx, pool, bill, owner); err != nil {
		t.Fatal(err)
	}
	if got := balance(t, pool, a.ws, a.id("2100")); got != -8420 {
		t.Fatalf("payables %d, want -8420", got)
	}
	if got := balance(t, pool, a.ws, a.id("1110")); got != 0 {
		t.Fatalf("an unpaid bill moved checking by %d", got)
	}

	paid, err := accounting.SettleBill(ctx, pool, a.ws, "power-2026-12", a.id("1110"), receiptDay.AddDate(0, 0, 10), owner)
	if err != nil || paid.Replayed {
		t.Fatalf("settle: %+v, %v", paid, err)
	}
	if got := balance(t, pool, a.ws, a.id("2100")); got != 0 {
		t.Errorf("payables after settlement %d, want 0", got)
	}
	if got := balance(t, pool, a.ws, a.id("1110")); got != -8420 {
		t.Errorf("checking after settlement %d", got)
	}
	if got := balance(t, pool, a.ws, a.id("6160")); got != 8420 {
		t.Errorf("electricity %d: the expense was repeated or lost", got)
	}
	// Settling again returns the first settlement; from another account
	// it is refused.
	again, err := accounting.SettleBill(ctx, pool, a.ws, "power-2026-12", a.id("1110"), receiptDay.AddDate(0, 0, 10), owner)
	if err != nil || !again.Replayed || again.JournalID != paid.JournalID {
		t.Errorf("settle twice: %+v, %v", again, err)
	}
	if _, err := accounting.SettleBill(ctx, pool, a.ws, "power-2026-12", a.id("1100"), receiptDay.AddDate(0, 0, 10), owner); !errors.Is(err, accounting.ErrReplayConflict) {
		t.Errorf("settle again from cash: %v", err)
	}
	if _, err := accounting.SettleBill(ctx, pool, a.ws, "no-such-bill", a.id("1110"), receiptDay, owner); !errors.Is(err, accounting.ErrNoBill) {
		t.Errorf("unknown bill: %v", err)
	}
	cashBuy := accounting.Receipt{WorkspaceID: a.ws, Key: "paid-already", Date: receiptDay, TotalCents: 500,
		Splits: []accounting.Split{{AccountID: a.id("6260"), Cents: 500}}, Paid: true, PaymentAccountID: a.id("1100")}
	if _, err := accounting.PostReceipt(ctx, pool, cashBuy, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.SettleBill(ctx, pool, a.ws, "paid-already", a.id("1110"), receiptDay, owner); !errors.Is(err, accounting.ErrNoBill) {
		t.Errorf("settling a paid receipt: %v", err)
	}
	if _, err := accounting.SettleBill(ctx, pool, a.ws, "power-2026-12", a.id("6150"), receiptDay, owner); err == nil {
		t.Error("settled from an expense account")
	}
}

// Only owners and admins of the business record receipts, only to its own
// accounts, and never to income.
func TestReceiptBoundaries(t *testing.T) {
	pool := booksPool(t, "books_receipt_roles")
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
	r := func(key string, splitAccount, payFrom int64) accounting.Receipt {
		return accounting.Receipt{WorkspaceID: a.ws, Key: key, Date: receiptDay, TotalCents: 1000,
			Splits: []accounting.Split{{AccountID: splitAccount, Cents: 1000}}, Paid: true, PaymentAccountID: payFrom}
	}
	if _, err := accounting.PostReceipt(ctx, pool, r("by-member", a.id("6260"), a.id("1110")), int64(member.ID)); !errors.Is(err, accounting.ErrNotApprover) {
		t.Errorf("member recorded a receipt: %v", err)
	}
	if _, err := accounting.PostReceipt(ctx, pool, r("by-b-owner", a.id("6260"), a.id("1110")), int64(b.owner.ID)); !errors.Is(err, accounting.ErrNotApprover) {
		t.Errorf("another shop's owner recorded a receipt: %v", err)
	}
	if _, err := accounting.SettleBill(ctx, pool, a.ws, "anything", a.id("1110"), receiptDay, int64(member.ID)); !errors.Is(err, accounting.ErrNotApprover) {
		t.Errorf("member settled a bill: %v", err)
	}
	if _, err := accounting.PostReceipt(ctx, pool, r("b-account", b.id("6260"), a.id("1110")), owner); !errors.Is(err, accounting.ErrAccount) {
		t.Errorf("split to another shop's account: %v", err)
	}
	if _, err := accounting.PostReceipt(ctx, pool, r("b-payment", a.id("6260"), b.id("1110")), owner); !errors.Is(err, accounting.ErrAccount) {
		t.Errorf("paid from another shop's account: %v", err)
	}
	if _, err := accounting.PostReceipt(ctx, pool, r("to-income", a.id("4100"), a.id("1110")), owner); !errors.Is(err, accounting.ErrReceiptAccount) {
		t.Errorf("split to revenue: %v", err)
	}
	if _, err := accounting.PostReceipt(ctx, pool, r("from-expense", a.id("6260"), a.id("6150")), owner); !errors.Is(err, accounting.ErrReceiptAccount) {
		t.Errorf("paid from an expense account: %v", err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals`); n != 0 {
		t.Errorf("%d journals after refused receipts", n)
	}
}
