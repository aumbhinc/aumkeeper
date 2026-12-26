package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Changing an invoice's dates (#1756): an order brought in from another
// system is often older than the day its invoice is made here. Posted
// journals never change, so moving the issue date posts a pair: the mirror
// of what the invoice posted on its old date, and the same entries again on
// the new one. The two cancel out, so the original issue journal is still
// the one a void or a refund reverses.
func invoiceRedateSource(way string, invoiceID, n int) string {
	return fmt.Sprintf("invoice-redate-%s:%d:%d", way, invoiceID, n)
}

func (r *invoiceRepository) SetDates(ctx context.Context, workspaceID, invoiceID int, issue, due time.Time, actorID int) error {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockDrawerWorkspace(ctx, tx, workspaceID); err != nil {
		return err
	}
	status, _, paid, err := lockInvoice(ctx, tx, workspaceID, invoiceID)
	if err != nil {
		return err
	}
	if status != domain.InvoiceStatusUnpaid {
		return ErrStatusChange
	}
	if cents(paid) > 0 {
		return ErrHasPayments
	}
	var number int
	var oldIssue, oldDue, ordered time.Time
	var sale bool
	if err := tx.QueryRow(ctx, `
		SELECT i.number, i.issue_date, i.due_date, o.order_date,
		       EXISTS (SELECT 1 FROM accounting_journals j WHERE j.workspace_id = i.workspace_id AND j.source_key = 'pos-sale:' || i.order_id)
		FROM invoices i JOIN orders o ON o.id = i.order_id
		WHERE i.id = $1 AND i.workspace_id = $2`, invoiceID, workspaceID).Scan(&number, &oldIssue, &oldDue, &ordered, &sale); err != nil {
		return fmt.Errorf("read invoice dates: %w", err)
	}
	if issue.Equal(oldIssue) && due.Equal(oldDue) {
		return nil
	}
	if !issue.Equal(oldIssue) {
		if sale {
			return ErrInvoiceSalePosted
		}
		if issue.Before(ordered) {
			return ErrInvoiceBeforeOrder
		}
		if err := moveInvoiceJournals(ctx, tx, workspaceID, invoiceID, number, oldIssue, issue, actorID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE invoices SET issue_date = $3, due_date = $4, updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2`, invoiceID, workspaceID, issue, due); err != nil {
		return fmt.Errorf("set invoice dates: %w", err)
	}
	return tx.Commit(ctx)
}

// moveInvoiceJournals takes the invoice's sale and cost of goods out of the
// books on from and puts them back on to. An invoice made before invoices
// posted has no entries, and nothing is posted for it.
func moveInvoiceJournals(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID, number int, from, to time.Time, actorID int) error {
	for _, day := range []time.Time{from, to} {
		if err := accounting.CheckPeriod(ctx, tx, int64(workspaceID), day); err != nil {
			return err
		}
	}
	rows, err := tx.Query(ctx, `
		SELECT l.account_id, l.debit_cents, l.credit_cents
		FROM accounting_journals j JOIN accounting_lines l ON l.workspace_id = j.workspace_id AND l.journal_id = j.id
		WHERE j.workspace_id = $1 AND j.posted AND j.source_key IN ($2, $3) ORDER BY l.id`,
		workspaceID, invoiceIssueSource(invoiceID), invoiceCostSource(invoiceID))
	if err != nil {
		return fmt.Errorf("read invoice journals: %w", err)
	}
	in, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (accounting.Line, error) {
		var l accounting.Line
		err := r.Scan(&l.AccountID, &l.DebitCents, &l.CreditCents)
		return l, err
	})
	if err != nil {
		return fmt.Errorf("read invoice journals: %w", err)
	}
	if len(in) == 0 {
		return nil
	}
	out := make([]accounting.Line, len(in))
	for i, l := range in {
		out[i] = accounting.Line{AccountID: l.AccountID, DebitCents: l.CreditCents, CreditCents: l.DebitCents}
	}
	// The invoice row is locked, so the next number is free.
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*)::int + 1 FROM accounting_journals WHERE workspace_id = $1 AND starts_with(source_key, $2)`,
		workspaceID, fmt.Sprintf("invoice-redate-in:%d:", invoiceID)).Scan(&n); err != nil {
		return fmt.Errorf("count invoice date changes: %w", err)
	}
	for _, e := range []struct {
		way   string
		day   time.Time
		lines []accounting.Line
		other time.Time
		words string
	}{{"out", from, out, to, "moved to"}, {"in", to, in, from, "moved from"}} {
		if _, err := accounting.PostEntry(ctx, tx, accounting.Journal{
			WorkspaceID: int64(workspaceID), Date: e.day, SourceKey: invoiceRedateSource(e.way, invoiceID, n),
			Description: fmt.Sprintf("Invoice %d %s %s", number, e.words, e.other.Format(time.DateOnly)),
			Lines:       e.lines, PostedBy: int64(actorID),
		}); err != nil {
			return fmt.Errorf("invoice date journal: %w", err)
		}
	}
	return nil
}
