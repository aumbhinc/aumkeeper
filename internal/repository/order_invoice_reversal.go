package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// invoiceReversal says when, and by whom, an order's invoice is reversed.
type invoiceReversal struct {
	Day     time.Time // the business day the reversal journals post on
	ActorID int
}

// reverseOrderInvoices undoes an open order's invoices inside the caller's
// transaction, with the same steps staff take by hand today: each payment
// is removed with its journal mirrored (DeletePayment) and kept as a
// returned payment, so the drawer and the reports show the money going back
// on rev.Day and keep the receipt on its own day (#1371), then the invoice is
// voided with its issue and cost journals mirrored (SetStatus). Nothing
// here calls a payment provider: money already handed over must be given
// back by the store. It refuses an order whose sale is already in a counter
// sale journal, as DeletePayment does. The caller holds the workspace lock,
// then the order lock; invoices are locked here, in that order.
func reverseOrderInvoices(ctx context.Context, tx pgx.Tx, workspaceID, orderID int, rev invoiceReversal) error {
	var posted bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounting_journals
		WHERE workspace_id = $1 AND source_key = 'pos-sale:' || $2::int::text AND posted)`,
		workspaceID, orderID).Scan(&posted); err != nil {
		return fmt.Errorf("check sale journal: %w", err)
	}
	if posted {
		return ErrPaymentPosted
	}
	if err := checkDrawerDay(ctx, tx, workspaceID, rev.Day); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		SELECT id FROM invoices WHERE workspace_id = $1 AND order_id = $2 AND status <> 'void'
		ORDER BY id FOR UPDATE`, workspaceID, orderID)
	if err != nil {
		return fmt.Errorf("lock order invoices: %w", err)
	}
	invoiceIDs, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return fmt.Errorf("lock order invoices: %w", err)
	}
	for _, invoiceID := range invoiceIDs {
		type payment struct {
			id     int
			method string
			cents  int64
			paidOn time.Time
		}
		prows, err := tx.Query(ctx, `
			SELECT id, method, round(amount * 100)::bigint, paid_on FROM invoice_payments
			WHERE workspace_id = $1 AND invoice_id = $2 ORDER BY id`, workspaceID, invoiceID)
		if err != nil {
			return fmt.Errorf("read invoice payments: %w", err)
		}
		payments, err := pgx.CollectRows(prows, func(row pgx.CollectableRow) (payment, error) {
			var p payment
			err := row.Scan(&p.id, &p.method, &p.cents, &p.paidOn)
			return p, err
		})
		if err != nil {
			return fmt.Errorf("read invoice payments: %w", err)
		}
		for _, p := range payments {
			if _, err := tx.Exec(ctx, `DELETE FROM invoice_payments WHERE id = $1 AND invoice_id = $2 AND workspace_id = $3`,
				p.id, invoiceID, workspaceID); err != nil {
				return fmt.Errorf("remove payment: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO invoice_payment_returns (workspace_id, invoice_id, payment_id, method, cents, paid_on, returned_on, returned_by)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
				workspaceID, invoiceID, p.id, p.method, p.cents, p.paidOn, rev.Day, nullIfZero(rev.ActorID)); err != nil {
				return fmt.Errorf("record returned payment: %w", err)
			}
			if err := reverseInvoicePayment(ctx, tx, workspaceID, invoiceID, p.id, rev.Day, p.method, p.cents); err != nil {
				return err
			}
		}
		if err := reverseInvoiceIssued(ctx, tx, workspaceID, invoiceID, rev.Day, rev.ActorID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE invoices SET status = 'void', amount_paid = 0, paid_on = NULL, updated_at = NOW()
			WHERE id = $1 AND workspace_id = $2`, invoiceID, workspaceID); err != nil {
			return fmt.Errorf("void invoice: %w", err)
		}
	}
	return nil
}
