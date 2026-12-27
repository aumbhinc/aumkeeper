package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// InvoiceTermsDays is how long after issue an invoice is due, when the app
// issues it itself at a handover. The invoice page's own terms are the same.
const InvoiceTermsDays = 30

// issueHandoverInvoice issues the invoice of an order handed over without
// one, inside the handover's transaction, so the sale, its tax, what the
// customer owes and what the goods cost reach the books with the goods
// (#1108 unpaid pickups, #1662 pay-later orders, #1663 free pickups). The
// caller holds the workspace lock (invoice numbering) and the order lock.
// Stock left when the order was placed and is not moved here.
//
// An order has at most one invoice and a voided one still counts, so an
// order that ever had one gets no new one and issued is false: it is
// handed over as before and the checks list it. An order given away free
// ($0.00) is settled at once, as a free counter sale is: its invoice is
// paid on the day, nothing is owed, and only the goods' cost posts.
func issueHandoverInvoice(ctx context.Context, tx pgx.Tx, workspaceID, orderID int, day time.Time, dueDays, actorID int) (issued bool, err error) {
	var invoiced bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM invoices WHERE order_id = $1 AND workspace_id = $2)`,
		orderID, workspaceID).Scan(&invoiced); err != nil {
		return false, fmt.Errorf("check invoice: %w", err)
	}
	if invoiced {
		return false, nil
	}
	day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	inv, err := issueInvoiceTx(ctx, tx, workspaceID, orderID, day, day.AddDate(0, 0, dueDays), actorID)
	if err != nil {
		return false, err
	}
	if cents(inv.Amount) == 0 {
		if _, err := tx.Exec(ctx, `UPDATE invoices SET status = 'paid', paid_on = $3, updated_at = NOW()
			WHERE id = $1 AND workspace_id = $2 AND status = 'unpaid' AND amount = 0`, inv.ID, workspaceID, day); err != nil {
			return false, fmt.Errorf("settle free invoice: %w", err)
		}
	}
	return true, nil
}
