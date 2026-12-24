package repository

import (
	"context"
	"fmt"
	"slices"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// AccountantQueryer is the database access the accountant export needs.
type AccountantQueryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// AccountantSale is one row of the "sales and tax" export: a fulfilled
// sale on its order date, or a refund or void on its reversal date.
// Amounts are in cents; reversals are negative. Subtotal and Discount are
// zero on reversals, which record only the net and tax they returned.
type AccountantSale struct {
	Date          time.Time
	Kind          string // "sale", "refund" or "void"
	OrderNumber   int
	InvoiceNumber int // 0 when the order has no invoice
	Customer      string
	SubtotalCents int64
	DiscountCents int64
	NetCents      int64
	TaxRate       string // percent, e.g. "8.250"
	TaxCents      int64
	// TaxInclusive means the order's prices, so its subtotal and discount,
	// had the tax inside them: subtotal - discount is then net plus tax.
	TaxInclusive bool
	// TaxRemovedCents is the part of the discount that is tax taken out of
	// the price of a sale with no tax (#1535).
	TaxRemovedCents int64
	Methods         []string // payment method keys used for the sale or refund
	// ByRate splits NetCents and TaxCents by how the lines were taxed. It is
	// nil for a business that never made a tax category (#1536): then
	// TaxRate covers the whole row.
	ByRate []domain.TaxAmount
	// HasTaxCategories reports whether any line was in a tax category. ByRate
	// can't say: it has no name where categories share a rate.
	HasTaxCategories bool
}

// AccountantPayment is one row of the "payments received" export: a
// payment on the day it was received, or money returned by a refund or
// void (negative) on its reversal date.
type AccountantPayment struct {
	Date          time.Time
	Kind          string // "payment", "refund" or "void"
	Method        string
	Cents         int64
	InvoiceNumber int
	OrderNumber   int
	Customer      string
}

// customerNameSQL names the customer aliased c, as the executive report does.
const customerNameSQL = `COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company, '')`

// AccountantSales lists workspaceID's sales, refunds and voids dated
// within [from, to]. It follows the definition of financial_sales_events
// (migration 000046), so its net and tax totals equal the executive
// report's. Customer names are read only when withNames is set.
func AccountantSales(ctx context.Context, db AccountantQueryer, workspaceID int, from, to time.Time, withNames bool) ([]AccountantSale, error) {
	rows, err := db.Query(ctx, `
		WITH events AS (
			SELECT o.order_date AS business_date, 'sale'::text AS kind, o.id AS order_id,
			       NULL::bigint AS reversal_id,
			       (o.subtotal * 100)::bigint AS subtotal, (o.discount * 100)::bigint AS discount,
			       ((o.total - o.tax) * 100)::bigint AS net, (o.tax * 100)::bigint AS tax
			FROM orders o
			WHERE o.workspace_id = $1 AND o.status = 'fulfilled'
			  AND o.order_date BETWEEN $2::date AND $3::date
			UNION ALL
			SELECT r.reversal_date, r.kind, o.id, r.id, 0, 0, -r.net_cents, -r.tax_cents
			FROM sale_reversals r
			JOIN orders o ON o.id = r.order_id AND o.status = 'fulfilled'
			WHERE o.workspace_id = $1 AND r.reversal_date BETWEEN $2::date AND $3::date
		)
		SELECT e.business_date, e.kind, o.number, COALESCE(inv.number, 0),
		       CASE WHEN $4 THEN `+customerNameSQL+` ELSE '' END,
		       e.subtotal, e.discount, e.net, o.tax_rate::text, e.tax, o.tax_inclusive,
		       CASE WHEN e.kind = 'sale' THEN (o.tax_removed * 100)::bigint ELSE 0 END,
		       COALESCE(tm.methods, '{}'),
		       CASE WHEN EXISTS (SELECT 1 FROM tax_categories WHERE workspace_id = $1) THEN (
		         SELECT jsonb_agg(jsonb_build_object('Kind', t.tax_kind, 'Rate', t.tax_rate, 'Category', t.tax_category,
		                                             'Net', t.net_cents, 'TaxCents', t.tax_cents))
		         FROM sale_tax_lines t WHERE t.workspace_id = $1 AND t.order_id = e.order_id
		           AND (t.reversal_id = e.reversal_id OR (t.reversal_id IS NULL AND e.reversal_id IS NULL))) END
		FROM events e
		JOIN orders o ON o.id = e.order_id AND o.workspace_id = $1
		LEFT JOIN customers c ON c.id = o.customer_id AND c.workspace_id = o.workspace_id
		LEFT JOIN LATERAL (
			SELECT i.number FROM invoices i
			WHERE i.order_id = o.id AND i.workspace_id = o.workspace_id AND i.status <> 'void'
			ORDER BY i.id LIMIT 1
		) inv ON TRUE
		LEFT JOIN LATERAL (
			SELECT array_agg(DISTINCT x.method ORDER BY x.method) AS methods FROM (
				SELECT p.method FROM invoice_payments p
				JOIN invoices i ON i.id = p.invoice_id AND i.workspace_id = p.workspace_id
				WHERE e.reversal_id IS NULL AND i.order_id = o.id
				  AND i.workspace_id = o.workspace_id AND i.status <> 'void'
				UNION ALL
				SELECT t.method FROM sale_reversal_tenders t WHERE t.reversal_id = e.reversal_id
			) x
		) tm ON TRUE
		ORDER BY e.business_date, o.number, e.reversal_id NULLS FIRST`,
		workspaceID, from, to, withNames)
	if err != nil {
		return nil, fmt.Errorf("accountant sales: %w", err)
	}
	defer rows.Close()
	var out []AccountantSale
	for rows.Next() {
		var s AccountantSale
		if err := rows.Scan(&s.Date, &s.Kind, &s.OrderNumber, &s.InvoiceNumber, &s.Customer,
			&s.SubtotalCents, &s.DiscountCents, &s.NetCents, &s.TaxRate, &s.TaxCents, &s.TaxInclusive, &s.TaxRemovedCents, &s.Methods, &s.ByRate); err != nil {
			return nil, fmt.Errorf("scan accountant sale: %w", err)
		}
		if s.Kind != "sale" {
			for i := range s.ByRate {
				s.ByRate[i].Net, s.ByRate[i].TaxCents = -s.ByRate[i].Net, -s.ByRate[i].TaxCents
			}
		}
		s.HasTaxCategories = slices.ContainsFunc(s.ByRate, func(a domain.TaxAmount) bool { return a.Category != "" })
		s.ByRate = domain.SumTax(s.ByRate)
		out = append(out, s)
	}
	return out, rows.Err()
}

// AccountantPayments lists workspaceID's payments and returned money dated
// within [from, to], read from financial_tender_events, so its total
// equals the executive report's net collections.
func AccountantPayments(ctx context.Context, db AccountantQueryer, workspaceID int, from, to time.Time, withNames bool) ([]AccountantPayment, error) {
	rows, err := db.Query(ctx, `
		SELECT e.business_date, COALESCE(e.reversal_kind, 'payment'), e.method, e.cents,
		       e.invoice_number, e.order_number,
		       CASE WHEN $4 THEN `+customerNameSQL+` ELSE '' END
		FROM financial_tender_events e
		LEFT JOIN customers c ON c.id = e.customer_id AND c.workspace_id = e.workspace_id
		WHERE e.workspace_id = $1 AND e.business_date BETWEEN $2::date AND $3::date
		ORDER BY e.business_date, e.payment_id, e.reversal_id NULLS FIRST`,
		workspaceID, from, to, withNames)
	if err != nil {
		return nil, fmt.Errorf("accountant payments: %w", err)
	}
	defer rows.Close()
	var out []AccountantPayment
	for rows.Next() {
		var p AccountantPayment
		if err := rows.Scan(&p.Date, &p.Kind, &p.Method, &p.Cents, &p.InvoiceNumber, &p.OrderNumber, &p.Customer); err != nil {
			return nil, fmt.Errorf("scan accountant payment: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
