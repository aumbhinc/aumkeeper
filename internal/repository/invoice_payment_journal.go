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
// before this shipped have none; ensureInvoiceOpening opens what they
// still owe at the first new payment on them, so a payment can never take
// receivables negative. No bulk back-post, no revenue in earlier periods.
func invoiceIssueSource(invoiceID int) string { return fmt.Sprintf("invoice-issue:%d", invoiceID) }

func invoiceIssueReversalSource(invoiceID int) string {
	return fmt.Sprintf("invoice-issue-reversal:%d", invoiceID)
}

// postInvoiceIssue posts the issue journal of a newly created invoice in
// tx. It has no existing entry to check: the invoice was just inserted,
// and the source key keeps a repeat to one journal anyway.
func postInvoiceIssue(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID int, actorID int) error {
	var number int
	var issue time.Time
	var total, tax int64
	if err := tx.QueryRow(ctx, `
		SELECT i.number, i.issue_date, round(i.amount * 100)::bigint, COALESCE(round(o.tax * 100), 0)::bigint
		FROM invoices i LEFT JOIN orders o ON o.id = i.order_id AND o.workspace_id = i.workspace_id
		WHERE i.id = $1 AND i.workspace_id = $2`, invoiceID, workspaceID).Scan(&number, &issue, &total, &tax); err != nil {
		return fmt.Errorf("read invoice to issue: %w", err)
	}
	if total < 0 {
		return nil // invoices.amount cannot be negative
	}
	if total == 0 {
		// Given away free: no revenue or receivable, but the goods still
		// cost what they cost, as on a free counter sale (#1656).
		return postInvoiceCost(ctx, tx, workspaceID, invoiceID, issue, actorID)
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
	return postInvoiceCost(ctx, tx, workspaceID, invoiceID, issue, actorID)
}

func invoiceCostSource(invoiceID int) string { return fmt.Sprintf("invoice-cost:%d", invoiceID) }

func invoiceCostReversalSource(invoiceID int) string {
	return fmt.Sprintf("invoice-cost-reversal:%d", invoiceID)
}

// postInvoiceCost posts the cost of the goods on an invoiced order, the
// same way a counter sale posts it: Dr 5100 cost of goods sold, Cr 1160
// inventory, from the cost snapshots of the items that left stock; a
// made-to-order dish posts none (see postSale). The stock left when the order
// was placed; the cost becomes a sale's cost when the order is invoiced,
// and comes back to inventory if the invoice is voided (the order then
// still only holds the stock). The source key is per invoice, so a later
// invoice for the same order posts its own cost. Nothing is posted for an
// order whose counter sale journal already holds its cost, for an invoice
// with no order, or when the cost is already posted.
func postInvoiceCost(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID int, day time.Time, actorID int) error {
	var orderID *int
	var number int
	if err := tx.QueryRow(ctx, `SELECT order_id, number FROM invoices WHERE id = $1 AND workspace_id = $2`,
		invoiceID, workspaceID).Scan(&orderID, &number); err != nil {
		return fmt.Errorf("read invoice for cost: %w", err)
	}
	if orderID == nil {
		return nil
	}
	var posted bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounting_journals WHERE workspace_id = $1 AND posted AND
		       (source_key = $2 OR source_key = 'pos-sale:' || $3::int::text))`,
		workspaceID, invoiceCostSource(invoiceID), *orderID).Scan(&posted); err != nil {
		return fmt.Errorf("check invoice cost journal: %w", err)
	}
	if posted {
		return nil
	}
	var cost int64
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM((unit_cost_snapshot * 100)::bigint * quantity * pack_units), 0)::bigint
		FROM order_items WHERE order_id = $1 AND unit_cost_snapshot IS NOT NULL AND stock_tracked`, *orderID).Scan(&cost); err != nil {
		return fmt.Errorf("invoice cost: %w", err)
	}
	if cost <= 0 {
		return nil
	}
	accounts, err := posAccounts(ctx, tx, workspaceID)
	if err != nil {
		return err
	}
	if _, err := accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(workspaceID), Date: day, SourceKey: invoiceCostSource(invoiceID),
		Description: fmt.Sprintf("Invoice %d: cost of goods", number),
		Lines: []accounting.Line{
			{AccountID: accounts["5100"], DebitCents: cost},
			{AccountID: accounts["1160"], CreditCents: cost},
		},
		PostedBy: int64(actorID),
	}); err != nil {
		return fmt.Errorf("invoice cost journal: %w", err)
	}
	return nil
}

func invoiceOpeningSource(invoiceID int) string {
	return fmt.Sprintf("invoice-ar-opening:%d", invoiceID)
}

// ensureInvoiceOpening is called before a new payment is inserted. An
// invoice issued before issue journals existed has no receivable in the
// books, so a payment would take receivables negative. At its first new
// payment it gets one opening entry for what it still owed before this
// payment: Dr 1150 / Cr 3190 opening balance equity, dated the payment's day.
// Revenue and tax for the sale are not posted: they belong to periods
// before the books held invoices. Payments recorded before this shipped
// have no journal, which is why the owed balance, not the invoice amount,
// is opened. Nothing is posted for an invoice that has an issue journal or
// whose counter sale journal holds it, and the source key admits one
// opening per invoice.
func ensureInvoiceOpening(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID int, day time.Time, actorID int) error {
	var number int
	var owed int64
	var orderID *int
	if err := tx.QueryRow(ctx, `
		SELECT number, round((amount - amount_paid) * 100)::bigint, order_id FROM invoices
		WHERE id = $1 AND workspace_id = $2`, invoiceID, workspaceID).Scan(&number, &owed, &orderID); err != nil {
		return fmt.Errorf("read invoice to open: %w", err)
	}
	if owed <= 0 {
		return nil
	}
	var exists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounting_journals WHERE workspace_id = $1 AND posted AND
		       (source_key = $2 OR source_key = $3 OR ($4::int IS NOT NULL AND source_key = 'pos-sale:' || $4::text)))`,
		workspaceID, invoiceIssueSource(invoiceID), invoiceOpeningSource(invoiceID), orderID).Scan(&exists); err != nil {
		return fmt.Errorf("check invoice journals: %w", err)
	}
	if exists {
		return nil
	}
	accounts, err := posAccounts(ctx, tx, workspaceID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO accounting_accounts (workspace_id,code,name,account_group,normal_side)
		VALUES ($1,'3190','Opening balance equity',3,'credit') ON CONFLICT (workspace_id,code) DO NOTHING`, workspaceID); err != nil {
		return err
	}
	var equity int64
	if err := tx.QueryRow(ctx, `
		SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = '3190' AND account_group = 3 AND normal_side = 'credit' AND active`,
		workspaceID).Scan(&equity); err != nil {
		return fmt.Errorf("resolve account 3190: %w", err)
	}
	if _, err := accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(workspaceID), Date: day, SourceKey: invoiceOpeningSource(invoiceID),
		Description: fmt.Sprintf("Invoice %d: balance owed when invoice journals began", number),
		Lines:       []accounting.Line{{AccountID: accounts["1150"], DebitCents: owed}, {AccountID: equity, CreditCents: owed}},
		PostedBy:    int64(actorID),
	}); err != nil {
		return fmt.Errorf("invoice opening journal: %w", err)
	}
	return nil
}

// reverseInvoiceIssued posts the mirror of an invoice's issue journal, of
// its cost of goods and of its opening entry, as the invoice is voided,
// each only if it exists.
func reverseInvoiceIssued(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID int, day time.Time, actorID int) error {
	if err := mirrorInvoiceJournal(ctx, tx, workspaceID, invoiceID, day, actorID, invoiceIssueSource(invoiceID), invoiceIssueReversalSource(invoiceID)); err != nil {
		return err
	}
	if err := mirrorInvoiceJournal(ctx, tx, workspaceID, invoiceID, day, actorID, invoiceCostSource(invoiceID), invoiceCostReversalSource(invoiceID)); err != nil {
		return err
	}
	return mirrorInvoiceJournal(ctx, tx, workspaceID, invoiceID, day, actorID, invoiceOpeningSource(invoiceID),
		fmt.Sprintf("invoice-ar-opening-reversal:%d", invoiceID))
}

func mirrorInvoiceJournal(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID int, day time.Time, actorID int, source, reversal string) error {
	var journalID int64
	err := tx.QueryRow(ctx, `SELECT id FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2 AND posted`,
		workspaceID, source).Scan(&journalID)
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
		WorkspaceID: int64(workspaceID), Date: day, SourceKey: reversal,
		Description: fmt.Sprintf("Invoice %d voided", invoiceID), Lines: lines, PostedBy: int64(actorID), Reverses: journalID,
	}); err != nil {
		return fmt.Errorf("invoice void journal: %w", err)
	}
	return nil
}
