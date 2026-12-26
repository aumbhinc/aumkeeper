package accounting

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// TaxOnBooks is what the ledger recorded, over a period, on the two tax
// accounts: tax collected on sales (CodeSalesTax) and tax recoverable on
// purchases (CodeRecoverableTax). It is a summary of records, not a tax
// return (#1538).
type TaxOnBooks struct {
	// CollectedCents is tax on sales and invoices less refunds and voids.
	CollectedCents int64
	// RecoverableCents is tax on supplier bills less vendor credits.
	RecoverableCents int64
	// OtherCents is everything else posted to either account, such as
	// opening balances and tax paid over, as owed (positive) or claimable
	// (negative). With it the three add up to what the accounts moved.
	OtherCents int64
}

// NetCents is collected less recoverable: owed when positive.
func (t TaxOnBooks) NetCents() int64 { return t.CollectedCents - t.RecoverableCents }

// TaxOnBooksFor reads posted journals dated from through to, inclusive.
// It only reads; callers authorize the workspace and the user.
func TaxOnBooksFor(ctx context.Context, q Querier, workspaceID int64, from, to time.Time) (TaxOnBooks, error) {
	rows, err := q.Query(ctx, `
		SELECT COALESCE(SUM(x.net) FILTER (WHERE x.kind = 'sale'), 0)::bigint,
		       COALESCE(-SUM(x.net) FILTER (WHERE x.kind = 'purchase'), 0)::bigint,
		       COALESCE(SUM(x.net) FILTER (WHERE x.kind = 'other'), 0)::bigint
		FROM (
			SELECT l.credit_cents - l.debit_cents AS net,
			       CASE WHEN a.code = $4 AND (j.source_key LIKE 'pos-%' OR j.source_key LIKE 'invoice-%') THEN 'sale'
			            WHEN a.code = $5 AND (j.source_key LIKE 'receipt:%' OR j.source_key LIKE 'vendor-credit:%') THEN 'purchase'
			            ELSE 'other' END AS kind
			FROM accounting_lines l
			JOIN accounting_journals j ON j.workspace_id = l.workspace_id AND j.id = l.journal_id
			     AND j.posted AND j.entry_date BETWEEN $2::date AND $3::date
			JOIN accounting_accounts a ON a.workspace_id = l.workspace_id AND a.id = l.account_id AND a.code IN ($4, $5)
			WHERE l.workspace_id = $1) x`,
		workspaceID, calendarDay(from), calendarDay(to), CodeSalesTax, CodeRecoverableTax)
	if err != nil {
		return TaxOnBooks{}, err
	}
	return pgx.CollectExactlyOneRow(rows, func(r pgx.CollectableRow) (TaxOnBooks, error) {
		var t TaxOnBooks
		err := r.Scan(&t.CollectedCents, &t.RecoverableCents, &t.OtherCents)
		return t, err
	})
}
