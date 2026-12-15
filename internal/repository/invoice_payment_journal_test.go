package repository

// #583 against a real database: an invoice payment posts Dr tender / Cr
// Accounts Receivable inside its own transaction, once, and removing it
// posts the mirror. Skipped without TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"testing"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

// codeBalances returns debits minus credits per account code over all
// posted journals of a workspace, in cents.
func (f *payKeyFixture) codeBalances(t *testing.T, ws int) map[string]int64 {
	t.Helper()
	rows, err := f.pool.Query(context.Background(), `
		SELECT a.code, SUM(l.debit_cents - l.credit_cents)::bigint
		FROM accounting_lines l
		JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id
		JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
		WHERE l.workspace_id = $1 AND j.posted GROUP BY a.code`, ws)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var code string
		var n int64
		if err := rows.Scan(&code, &n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			out[code] = n
		}
	}
	return out
}

func (f *payKeyFixture) trialBalanced(t *testing.T) {
	t.Helper()
	tb, err := accounting.TrialBalanceAsOf(context.Background(), f.pool, int64(f.ws.ID), int64(f.ws.CreatedBy), f.day.AddDate(0, 0, 30))
	if err != nil {
		t.Fatalf("trial balance: %v", err)
	}
	if tb.TotalDebit != tb.TotalCredit {
		t.Errorf("trial balance debits %d, credits %d", tb.TotalDebit, tb.TotalCredit)
	}
}

func (f *payKeyFixture) paymentID(t *testing.T) int {
	t.Helper()
	var id int
	if err := f.pool.QueryRow(context.Background(), `SELECT id FROM invoice_payments WHERE workspace_id = $1 AND invoice_id = $2 ORDER BY id DESC LIMIT 1`,
		f.ws.ID, f.inv.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestInvoicePaymentPostsJournal(t *testing.T) {
	f := newPayKeyFixture(t)
	// A part payment of $100 in cash: Dr cash 10000 / Cr A/R 10000.
	if _, err := f.pay(100, "form-key-journal01"); err != nil {
		t.Fatal(err)
	}
	if b := f.codeBalances(t, f.ws.ID); len(b) != 2 || b["1100"] != 10000 || b["1150"] != -10000 {
		t.Fatalf("after $100: %v, want 1100 +10000 and 1150 -10000", b)
	}
	// The $184 balance by check: the noncash tender account takes it.
	if _, err := f.repo.AddPayment(context.Background(), f.ws.ID, f.inv.ID,
		domain.InvoicePayment{PaidOn: f.day, Amount: 184, Method: domain.PayCheck, RequestKey: "form-key-journal02"}, 0); err != nil {
		t.Fatal(err)
	}
	b := f.codeBalances(t, f.ws.ID)
	if b["1100"] != 10000 || b["1141"] != 18400 || b["1150"] != -28400 {
		t.Fatalf("after $284: %v, want 1100 10000, 1141 18400, 1150 -28400", b)
	}
	f.trialBalanced(t)
	// Over-payment is still refused and posts nothing.
	if _, err := f.pay(1, "form-key-journal03"); !errors.Is(err, ErrStatusChange) && !errors.Is(err, ErrOverpayment) {
		t.Errorf("payment on a paid invoice: %v", err)
	}
	if got := f.codeBalances(t, f.ws.ID); got["1150"] != -28400 {
		t.Errorf("refused payment moved the books: %v", got)
	}
}

func TestInvoicePaymentFullPaymentPosts(t *testing.T) {
	f := newPayKeyFixture(t)
	inv, err := f.pay(284, "form-key-journal04")
	if err != nil || inv.Status != domain.InvoiceStatusPaid {
		t.Fatalf("pay in full: %+v %v", inv, err)
	}
	if b := f.codeBalances(t, f.ws.ID); len(b) != 2 || b["1100"] != 28400 || b["1150"] != -28400 {
		t.Fatalf("books %v, want 1100 +28400 and 1150 -28400", b)
	}
	f.trialBalanced(t)
}

func TestInvoicePaymentRetryPostsOnce(t *testing.T) {
	f := newPayKeyFixture(t)
	for i := 0; i < 3; i++ {
		if _, err := f.pay(100, "form-key-journal05"); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.countJournals(t, f.ws.ID); n != 1 {
		t.Errorf("journals = %d, want 1", n)
	}
	if b := f.codeBalances(t, f.ws.ID); b["1100"] != 10000 || b["1150"] != -10000 {
		t.Errorf("books %v", b)
	}
}

func (f *payKeyFixture) countJournals(t *testing.T, ws int) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1`, ws).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestInvoicePaymentSetStatusPaidPosts(t *testing.T) {
	f := newPayKeyFixture(t)
	if _, err := f.pay(84, "form-key-journal06"); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.SetStatus(context.Background(), f.ws.ID, f.inv.ID, domain.InvoiceStatusPaid, f.day); err != nil {
		t.Fatal(err)
	}
	// The $200 balance is recorded as method "other": noncash clearing.
	b := f.codeBalances(t, f.ws.ID)
	if b["1100"] != 8400 || b["1141"] != 20000 || b["1150"] != -28400 {
		t.Errorf("books %v, want 1100 8400, 1141 20000, 1150 -28400", b)
	}
	f.trialBalanced(t)
}

func TestInvoicePaymentReversalMirrors(t *testing.T) {
	f := newPayKeyFixture(t)
	ctx := context.Background()
	if _, err := f.pay(284, "form-key-journal07"); err != nil {
		t.Fatal(err)
	}
	id := f.paymentID(t)
	if err := f.repo.DeletePayment(ctx, f.ws.ID, f.inv.ID, id); err != nil {
		t.Fatal(err)
	}
	if b := f.codeBalances(t, f.ws.ID); len(b) != 0 {
		t.Errorf("books after removal %v, want every account back to zero", b)
	}
	if n := f.countJournals(t, f.ws.ID); n != 2 {
		t.Errorf("journals = %d, want the payment and its mirror", n)
	}
	var reverses int
	if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2 AND reverses_journal_id IS NOT NULL AND posted`,
		f.ws.ID, invoicePaymentReversalSource(id)).Scan(&reverses); err != nil || reverses != 1 {
		t.Errorf("mirror journal linked to the original: %d %v", reverses, err)
	}
	f.trialBalanced(t)
	// Paying again posts a fresh entry under the new payment's id.
	if _, err := f.pay(284, "form-key-journal08"); err != nil {
		t.Fatal(err)
	}
	if b := f.codeBalances(t, f.ws.ID); b["1100"] != 28400 || b["1150"] != -28400 {
		t.Errorf("books after paying again %v", b)
	}
}

// A payment recorded before payments posted has no journal; removing it
// must not invent a reversal.
func TestInvoicePaymentReversalOfUnpostedHistoricalPayment(t *testing.T) {
	f := newPayKeyFixture(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `INSERT INTO invoice_payments (workspace_id, invoice_id, paid_on, amount, method)
		VALUES ($1, $2, $3, 100, 'cash')`, f.ws.ID, f.inv.ID, f.day); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE invoices SET amount_paid = 100 WHERE id = $1`, f.inv.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.DeletePayment(ctx, f.ws.ID, f.inv.ID, f.paymentID(t)); err != nil {
		t.Fatal(err)
	}
	if n := f.countJournals(t, f.ws.ID); n != 0 {
		t.Errorf("journals = %d, want none", n)
	}
}

func TestInvoicePaymentLeavesOtherWorkspaceUntouched(t *testing.T) {
	f := newPayKeyFixture(t)
	if _, err := f.pay(284, "form-key-journal09"); err != nil {
		t.Fatal(err)
	}
	if n := f.countJournals(t, f.other.ID); n != 0 {
		t.Errorf("other workspace has %d journals", n)
	}
	if b := f.codeBalances(t, f.other.ID); len(b) != 0 {
		t.Errorf("other workspace balances %v", b)
	}
	// A payment attempted from the other workspace is refused and posts nothing.
	if _, err := f.repo.AddPayment(context.Background(), f.other.ID, f.inv.ID,
		domain.InvoicePayment{PaidOn: f.day, Amount: 10, Method: domain.PayCash}, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("cross-workspace payment: %v", err)
	}
	if n := f.countJournals(t, f.other.ID); n != 0 {
		t.Errorf("other workspace has %d journals after a refused payment", n)
	}
}
