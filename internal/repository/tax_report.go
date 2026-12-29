package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
)

// TaxReport is the tax collected at each rate in a date range (#1536), read
// from the books: every sale, invoice, refund and void as it was posted to
// Sales tax payable (2130), split by how its lines were taxed.
type TaxReport struct {
	Rates []TaxReportRate
	// LedgerCents is what the account itself gained in the range, and
	// OtherCents the part of it from entries that aren't sales, such as
	// paying the tax office. The rates' tax plus OtherCents is LedgerCents.
	LedgerCents, OtherCents int64
	// UnpostedSales is how many handed-over sales of the range the books
	// don't hold, and UnpostedCents their tax. AumKeeper didn't always post
	// sales; those are in the sales report but not here.
	UnpostedSales int
	UnpostedCents int64
}

// TaxReportRate is one rate's sales, what came back in refunds and voids,
// and (embedded) what is left.
type TaxReportRate struct {
	domain.TaxAmount
	SoldNet, SoldTax         int64
	ReturnedNet, ReturnedTax int64
}

// Tax is the tax collected at every rate, less refunds.
func (t TaxReport) Tax() int64 {
	var sum int64
	for _, r := range t.Rates {
		sum += r.TaxCents
	}
	return sum
}

// Balanced reports whether the rates explain the account exactly.
func (t TaxReport) Balanced() bool { return t.Tax()+t.OtherCents == t.LedgerCents }

// saleJournalsSQL lists the posted journals of $1 dated $2 to $3 that record
// a sale: which order or reversal each one is, and whether it adds (1), takes
// back a return or a void (-1) or takes out a sale whose invoice moved to
// another day (-2), which is not a return. The source keys are those of postSale, postInvoiceIssue,
// reverseInvoiceIssued, moveInvoiceJournals and postSaleReversal.
const saleJournalsSQL = `
	SELECT j.id, 1 AS sign, substr(j.source_key, length('pos-sale:') + 1)::bigint AS order_id, NULL::bigint AS reversal_id
	FROM accounting_journals j
	WHERE j.workspace_id = $1 AND j.posted AND j.entry_date BETWEEN $2 AND $3 AND j.source_key ~ '^pos-sale:[0-9]+$'
	UNION ALL
	SELECT j.id, CASE WHEN j.source_key LIKE 'invoice-issue:%' THEN 1 ELSE -1 END, i.order_id, NULL
	FROM accounting_journals j JOIN invoices i ON i.workspace_id = j.workspace_id
	     AND j.source_key IN ('invoice-issue:' || i.id, 'invoice-issue-reversal:' || i.id)
	WHERE j.workspace_id = $1 AND j.posted AND j.entry_date BETWEEN $2 AND $3 AND i.order_id IS NOT NULL
	UNION ALL
	SELECT j.id, CASE WHEN j.source_key LIKE 'invoice-redate-in:%' THEN 1 ELSE -2 END, i.order_id, NULL
	FROM accounting_journals j JOIN invoices i ON i.workspace_id = j.workspace_id
	     AND j.source_key ~ '^invoice-redate-(in|out):' AND split_part(j.source_key, ':', 2) = i.id::text
	WHERE j.workspace_id = $1 AND j.posted AND j.entry_date BETWEEN $2 AND $3 AND i.order_id IS NOT NULL
	UNION ALL
	SELECT j.id, -1, NULL, substr(j.source_key, length('pos-reversal:') + 1)::bigint
	FROM accounting_journals j
	WHERE j.workspace_id = $1 AND j.posted AND j.entry_date BETWEEN $2 AND $3 AND j.source_key ~ '^pos-reversal:[0-9]+$'`

// TaxByRate builds the report for the inclusive dates from and to.
func TaxByRate(ctx context.Context, q db, workspaceID int, from, to time.Time) (TaxReport, error) {
	var out TaxReport
	rows, err := q.Query(ctx, `
		WITH docs AS MATERIALIZED (`+saleJournalsSQL+`)
		SELECT t.tax_kind, t.tax_rate::float8, t.tax_category, d.sign, SUM(t.net_cents)::bigint, SUM(t.tax_cents)::bigint
		FROM docs d JOIN sale_tax_lines t ON t.workspace_id = $1
		     AND CASE WHEN d.reversal_id IS NULL THEN t.order_id = d.order_id AND t.reversal_id IS NULL ELSE t.reversal_id = d.reversal_id END
		GROUP BY 1, 2, 3, 4 ORDER BY 1, 2, 3, 4`, workspaceID, from, to)
	if err != nil {
		return out, fmt.Errorf("tax by rate: %w", err)
	}
	defer rows.Close()
	var sold, returned, all []domain.TaxAmount
	for rows.Next() {
		var a domain.TaxAmount
		var category *string
		var sign int
		if err := rows.Scan(&a.Kind, &a.Rate, &category, &sign, &a.Net, &a.TaxCents); err != nil {
			return out, fmt.Errorf("scan tax by rate: %w", err)
		}
		if category != nil {
			a.Category = *category
		}
		switch {
		case sign > 0:
			sold = append(sold, a)
		case sign == -2:
			a.Net, a.TaxCents = -a.Net, -a.TaxCents
			sold = append(sold, a)
		default:
			returned = append(returned, a)
			a.Net, a.TaxCents = -a.Net, -a.TaxCents
		}
		all = append(all, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("tax by rate: %w", err)
	}
	find := func(list []domain.TaxAmount, code string) (net, tax int64) {
		for _, a := range list {
			if a.Code() == code {
				return a.Net, a.TaxCents
			}
		}
		return 0, 0
	}
	sold, returned = domain.SumTax(sold), domain.SumTax(returned)
	for _, a := range domain.SumTax(all) {
		r := TaxReportRate{TaxAmount: a}
		r.SoldNet, r.SoldTax = find(sold, a.Code())
		r.ReturnedNet, r.ReturnedTax = find(returned, a.Code())
		out.Rates = append(out.Rates, r)
	}

	if err := q.QueryRow(ctx, `
		WITH docs AS MATERIALIZED (`+saleJournalsSQL+`)
		SELECT COALESCE(SUM(l.credit_cents - l.debit_cents), 0)::bigint,
		       COALESCE(SUM(l.credit_cents - l.debit_cents) FILTER (WHERE NOT EXISTS (SELECT 1 FROM docs d WHERE d.id = j.id)), 0)::bigint
		FROM accounting_journals j
		JOIN accounting_lines l ON l.workspace_id = j.workspace_id AND l.journal_id = j.id
		JOIN accounting_accounts a ON a.workspace_id = l.workspace_id AND a.id = l.account_id AND a.code = '2130'
		WHERE j.workspace_id = $1 AND j.posted AND j.entry_date BETWEEN $2 AND $3`, workspaceID, from, to).
		Scan(&out.LedgerCents, &out.OtherCents); err != nil {
		return out, fmt.Errorf("sales tax payable: %w", err)
	}
	if err := q.QueryRow(ctx, `
		SELECT count(*)::int, COALESCE(SUM((o.tax * 100)::bigint), 0)::bigint FROM orders o
		WHERE o.workspace_id = $1 AND o.status = 'fulfilled' AND o.total > 0 AND o.order_date BETWEEN $2 AND $3
		  AND NOT EXISTS (SELECT 1 FROM accounting_journals j WHERE j.workspace_id = $1 AND j.posted AND j.source_key = 'pos-sale:' || o.id)
		  AND NOT EXISTS (SELECT 1 FROM invoices i JOIN accounting_journals j ON j.workspace_id = i.workspace_id AND j.posted
		                  AND j.source_key = 'invoice-issue:' || i.id WHERE i.workspace_id = $1 AND i.order_id = o.id)`,
		workspaceID, from, to).Scan(&out.UnpostedSales, &out.UnpostedCents); err != nil {
		return out, fmt.Errorf("sales not in the books: %w", err)
	}
	return out, nil
}
