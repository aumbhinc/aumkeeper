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
