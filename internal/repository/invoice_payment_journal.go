package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/accounting"

	"github.com/jackc/pgx/v5"
)

// Invoice payment journals (#583): a payment recorded on an invoice posts
// Dr tender / Cr Accounts Receivable (1150) for the paid amount, inside
// the payment's own transaction. The tender account is the one counter
// sales use (posTender): cash on hand for cash, the recorded noncash
// clearing account for every other method. Removing a payment posts the
// mirror entry. Each payment has one source key, so a retry posts once.
//
// Counter sales are not posted here: their payments are part of the sale
// journal (postSale), which already debits the tenders and receivables.
// Only AddPayment and SetStatus call postInvoicePayment.
//
// Known gap, stated on the PR: issuing an invoice (Create) posts nothing,
// so for an invoice issued outside the counter, receivables are credited
// by the payment without an earlier debit for the sale. Payments recorded
// before this shipped have no journal; removing one posts nothing.
func invoicePaymentSource(paymentID int) string { return fmt.Sprintf("invoice-payment:%d", paymentID) }

func invoicePaymentReversalSource(paymentID int) string {
	return fmt.Sprintf("invoice-payment-reversal:%d", paymentID)
}

func invoicePaymentLines(accounts map[string]int64, method string, amount int64, reverse bool) []accounting.Line {
	tender := posTender(accounts, method, amount).AccountID
	debit := accounting.Line{AccountID: tender, DebitCents: amount}
	credit := accounting.Line{AccountID: accounts["1150"], CreditCents: amount}
	if reverse {
		debit = accounting.Line{AccountID: tender, CreditCents: amount}
		credit = accounting.Line{AccountID: accounts["1150"], DebitCents: amount}
	}
	return []accounting.Line{debit, credit}
}

// postInvoicePayment posts the journal for payment paymentID in tx.
func postInvoicePayment(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID, paymentID int, number int, day time.Time, method string, amount int64, actorID int) error {
	if amount <= 0 {
		return nil
	}
	accounts, err := posAccounts(ctx, tx, workspaceID)
	if err != nil {
		return err
	}
	_, err = accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(workspaceID), Date: day, SourceKey: invoicePaymentSource(paymentID),
		Description: fmt.Sprintf("Payment on invoice %d", number),
		Lines:       invoicePaymentLines(accounts, method, amount, false), PostedBy: int64(actorID),
	})
	if err != nil {
		return fmt.Errorf("invoice payment journal: %w", err)
	}
	return nil
}

// reverseInvoicePayment posts the mirror of a payment's journal in tx, as
// the payment is removed. A payment with no journal (recorded before
// payments posted) has nothing to mirror.
func reverseInvoicePayment(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID, paymentID int, day time.Time, method string, amount int64) error {
	var journalID int64
	err := tx.QueryRow(ctx, `SELECT id FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2 AND posted`,
		workspaceID, invoicePaymentSource(paymentID)).Scan(&journalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read payment journal: %w", err)
	}
	accounts, err := posAccounts(ctx, tx, workspaceID)
	if err != nil {
		return err
	}
	_, err = accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(workspaceID), Date: day, SourceKey: invoicePaymentReversalSource(paymentID),
		Description: fmt.Sprintf("Payment removed from invoice %d", invoiceID),
		Lines:       invoicePaymentLines(accounts, method, amount, true), Reverses: journalID,
	})
	if err != nil {
		return fmt.Errorf("invoice payment reversal journal: %w", err)
	}
	return nil
}

// Invoice issue journals (#583): an invoice issued outside the counter
// posts Dr Accounts Receivable / Cr revenue and Cr sales tax payable for
// its amount, with the tax split the counter sale on account uses
// (SaleLinesWithDue, posAccounts: 1150, 4090, 2130). There is no draft
// state: an invoice is issued when it is created. No cost of goods sold is
// posted here (a counter sale posts its own from cost snapshots); that
// stays with stock accounting.
//
// A counter sale's invoice is covered by the sale's own journal
// (pos-sale:<order id>), so it never posts an issue entry. Invoices issued
// before this shipped have none; ensureInvoiceIssued posts the missing one
// at the first new payment on them, dated the invoice's issue date, so a
// payment can never take receivables negative. No bulk back-post.
func invoiceIssueSource(invoiceID int) string { return fmt.Sprintf("invoice-issue:%d", invoiceID) }

func invoiceIssueReversalSource(invoiceID int) string {
	return fmt.Sprintf("invoice-issue-reversal:%d", invoiceID)
}

// ensureInvoiceIssued posts invoice invoiceID's issue journal in tx unless
// the invoice's counter sale journal or an issue journal already exists.
// Idempotent: the source key admits one issue journal per invoice.
func ensureInvoiceIssued(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID int, actorID int) error {
	var number int
	var issue time.Time
	var total, tax int64
	var orderID *int
	if err := tx.QueryRow(ctx, `
		SELECT i.number, i.issue_date, round(i.amount * 100)::bigint, COALESCE(round(o.tax * 100), 0)::bigint, i.order_id
		FROM invoices i LEFT JOIN orders o ON o.id = i.order_id AND o.workspace_id = i.workspace_id
		WHERE i.id = $1 AND i.workspace_id = $2`, invoiceID, workspaceID).Scan(&number, &issue, &total, &tax, &orderID); err != nil {
		return fmt.Errorf("read invoice to issue: %w", err)
	}
	if total <= 0 {
		return nil
	}
	var exists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounting_journals WHERE workspace_id = $1 AND posted AND
		       (source_key = $2 OR ($3::int IS NOT NULL AND source_key = 'pos-sale:' || $3::text)))`,
		workspaceID, invoiceIssueSource(invoiceID), orderID).Scan(&exists); err != nil {
		return fmt.Errorf("check issue journal: %w", err)
	}
	if exists {
		return nil
	}
	if tax > total {
		tax = total
	}
	accounts, err := posAccounts(ctx, tx, workspaceID)
	if err != nil {
		return err
	}
	lines, err := accounting.SaleLinesWithDue(posSaleAccounts(accounts), total-tax, tax, 0, nil, total)
	if err != nil {
		return fmt.Errorf("invoice issue journal: %w", err)
	}
	if _, err := accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(workspaceID), Date: issue, SourceKey: invoiceIssueSource(invoiceID),
		Description: fmt.Sprintf("Invoice %d issued", number), Lines: lines, PostedBy: int64(actorID),
	}); err != nil {
		return fmt.Errorf("invoice issue journal: %w", err)
	}
	return nil
}

// reverseInvoiceIssued posts the mirror of an invoice's issue journal as
// the invoice is voided, only if that journal exists.
func reverseInvoiceIssued(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID int, day time.Time, actorID int) error {
	var journalID int64
	err := tx.QueryRow(ctx, `SELECT id FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2 AND posted`,
		workspaceID, invoiceIssueSource(invoiceID)).Scan(&journalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read issue journal: %w", err)
	}
	rows, err := tx.Query(ctx, `SELECT account_id, debit_cents, credit_cents FROM accounting_lines
		WHERE workspace_id = $1 AND journal_id = $2 ORDER BY id`, workspaceID, journalID)
	if err != nil {
		return err
	}
	lines, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (accounting.Line, error) {
		var l accounting.Line
		err := r.Scan(&l.AccountID, &l.CreditCents, &l.DebitCents) // swapped: the mirror
		return l, err
	})
	if err != nil {
		return err
	}
	if _, err := accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(workspaceID), Date: day, SourceKey: invoiceIssueReversalSource(invoiceID),
		Description: fmt.Sprintf("Invoice %d voided", invoiceID), Lines: lines, PostedBy: int64(actorID), Reverses: journalID,
	}); err != nil {
		return fmt.Errorf("invoice void journal: %w", err)
	}
	return nil
}
