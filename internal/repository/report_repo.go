package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

type ReportRepository interface {
	// Executive builds the executive summary for workspaceID. from and to
	// are inclusive dates; start and end are the instants the range
	// begins and ends in the workspace's time zone (for staff hours);
	// today is the current date (for overdue invoices).
	Executive(ctx context.Context, workspaceID int, from, to, today, start, end time.Time) (domain.ExecutiveSummary, error)
	// Waste totals stock taken out as damaged, expired or lost between the
	// instants start (inclusive) and end (exclusive), by product (#1117).
	Waste(ctx context.Context, workspaceID int, start, end time.Time) (domain.WasteReport, error)
	// ProductReport adds up every product sold or returned between the
	// inclusive dates from and to (#1653), in no particular order. channel
	// is an order channel, or "" for all of them.
	ProductReport(ctx context.Context, workspaceID int, from, to time.Time, channel string) (domain.ProductReport, error)
	// TaxOnBooks is the tax on sales and purchases posted from from to to,
	// inclusive (#1538).
	TaxOnBooks(ctx context.Context, workspaceID int, from, to time.Time) (accounting.TaxOnBooks, error)
}

type reportRepository struct {
	repos *Repositories
}

func NewReportRepository(r *Repositories) ReportRepository {
	return &reportRepository{repos: r}
}

func (r *reportRepository) TaxOnBooks(ctx context.Context, ws int, from, to time.Time) (accounting.TaxOnBooks, error) {
	t, err := accounting.TaxOnBooksFor(ctx, r.repos.DB, int64(ws), from, to)
	if err != nil {
		return t, fmt.Errorf("tax on books: %w", err)
	}
	return t, nil
}

func (r *reportRepository) Executive(ctx context.Context, ws int, from, to, today, start, end time.Time) (domain.ExecutiveSummary, error) {
	s := domain.ExecutiveSummary{From: from, To: to}
	db, err := r.repos.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return s, err
	}
	defer db.Rollback(ctx)
	rows, err := db.Query(ctx, `
		WITH daily AS (
			SELECT business_date, SUM(sale_count) AS orders,
			       SUM(net_cents) AS net, SUM(tax_cents) AS tax
			FROM financial_sales_events
			WHERE workspace_id = $1 AND business_date BETWEEN $2::date AND $3::date
			GROUP BY business_date
		)
		SELECT d::date, COALESCE(e.orders, 0), COALESCE(e.net, 0)::bigint, COALESCE(e.tax, 0)::bigint
		FROM generate_series($2::date, $3::date, interval '1 day') d
		LEFT JOIN daily e ON e.business_date = d::date ORDER BY d`, ws, from, to)
	if err != nil {
		return s, fmt.Errorf("daily sales: %w", err)
	}
	var netCents, taxCents int64
	for rows.Next() {
		var d domain.DailyAmount
		var count int
		var net, tax int64
		if err := rows.Scan(&d.Day, &count, &net, &tax); err != nil {
			rows.Close()
			return s, fmt.Errorf("scan day: %w", err)
		}
		s.Orders += count
		netCents += net
		taxCents += tax
		d.Amount = domain.Dollars(net)
		s.DailySales = append(s.DailySales, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return s, fmt.Errorf("daily sales: %w", err)
	}

	s.Sales, s.SalesTax = domain.Dollars(netCents), domain.Dollars(taxCents)
	profit, err := readProfit(ctx, db, ws, from, to)
	if err != nil {
		return s, err
	}
	gross, known := profit.GrossProfit()
	s.GrossProfit, s.GrossProfitKnown = domain.Dollars(gross), known
	s.EstimatedFoodCost = domain.Dollars(profit.EstimatedCostCents)
	s.UncountedCost = domain.Dollars(profit.UncountedCostCents)
	if s.Food, err = readFoodCosts(ctx, db, ws, from, to, profit); err != nil {
		return s, err
	}
	s.FoodBought = domain.Dollars(s.Food.Bought)
	s.MissingSalesCosts, s.MissingReturnCosts = profit.MissingOrders, profit.MissingReversals
	if !known && profit.MissingOrders > 0 {
		if s.MissingCostProducts, s.MissingCostMore, err = readMissingCostProducts(ctx, db, ws, from, to); err != nil {
			return s, err
		}
	}

	if err := db.QueryRow(ctx, `
		SELECT
		  COALESCE(SUM(amount) FILTER (WHERE status <> 'void' AND issue_date BETWEEN $2 AND $3), 0)::float8,
		  (SELECT (COALESCE(SUM(cents), 0) / 100.0)::float8 FROM financial_tender_events
		     WHERE workspace_id = $1 AND business_date BETWEEN $2 AND $3),
		  COALESCE(SUM(amount - amount_paid) FILTER (WHERE status = 'unpaid'), 0)::float8,
		  COALESCE(SUM(amount - amount_paid) FILTER (WHERE status = 'unpaid' AND due_date < $4), 0)::float8,
		  COUNT(*) FILTER (WHERE status = 'unpaid' AND due_date < $4)
		FROM invoices WHERE workspace_id = $1`,
		ws, from, to, today).Scan(&s.Invoiced, &s.Collected, &s.Outstanding, &s.Overdue, &s.OverdueCount); err != nil {
		return s, fmt.Errorf("invoices: %w", err)
	}

	ranked := func(query string) ([]domain.RankedAmount, error) {
		rows, err := db.Query(ctx, query, ws, from, to)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []domain.RankedAmount
		for rows.Next() {
			var a domain.RankedAmount
			if err := rows.Scan(&a.Name, &a.Quantity, &a.Amount); err != nil {
				return nil, err
			}
			out = append(out, a)
		}
		return out, rows.Err()
	}
	if s.TopProducts, err = ranked(topProductsSQL); err != nil {
		return s, fmt.Errorf("top products: %w", err)
	}
	if s.TopCustomers, err = ranked(`
		SELECT COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company),
		       SUM(e.sale_count)::int, (SUM(e.net_cents) / 100.0)::float8
		FROM financial_sales_events e
		JOIN customers c ON c.id = e.customer_id AND c.workspace_id = e.workspace_id
		WHERE e.workspace_id = $1 AND e.business_date BETWEEN $2 AND $3
		GROUP BY c.id
		ORDER BY 3 DESC, 1 LIMIT 5`); err != nil {
		return s, fmt.Errorf("top customers: %w", err)
	}

	rows, err = db.Query(ctx, `
		SELECT id, sku, name, unit, stock_quantity, reorder_level
		FROM products p
		WHERE workspace_id = $1 AND status = 'active' AND track_stock AND reorder_level > 0 AND stock_quantity <= reorder_level
		  AND NOT `+neverCounted("$1")+`
		ORDER BY stock_quantity, lower(name) LIMIT 10`, ws)
	if err != nil {
		return s, fmt.Errorf("low stock: %w", err)
	}
	for rows.Next() {
		var p domain.Product
		if err := rows.Scan(&p.ID, &p.SKU, &p.Name, &p.Unit, &p.StockQuantity, &p.ReorderLevel); err != nil {
			rows.Close()
			return s, fmt.Errorf("scan low stock: %w", err)
		}
		s.LowStock = append(s.LowStock, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return s, fmt.Errorf("low stock: %w", err)
	}
	if s.NotCounted, err = NotCountedProducts(ctx, db, ws); err != nil {
		return s, err
	}

	if err := db.QueryRow(ctx, `
		SELECT COALESCE(SUM(EXTRACT(EPOCH FROM
		         LEAST(COALESCE(t.clock_out, NOW()), $3) - GREATEST(t.clock_in, $2))), 0)::float8 / 3600,
		       (SELECT COUNT(*) FROM staff WHERE workspace_id = $1 AND status = 'active')
		FROM time_entries t JOIN staff st ON st.id = t.staff_id
		WHERE st.workspace_id = $1 AND t.clock_in < $3 AND COALESCE(t.clock_out, NOW()) > $2`,
		ws, start, end).Scan(&s.StaffHours, &s.ActiveStaff); err != nil {
		return s, fmt.Errorf("staff hours: %w", err)
	}

	return s, nil
}

// lineSharesSQL divides each order in the CTE orders_in_scope among its lines
// (the CTE "lines"), as a refund divides it. Lines taxed alike form a group,
// and lo to hi is a line's stretch of the group's base: its net sales, or the
// whole price when prices include tax, with "tax" then the tax inside the
// base. Lines keep their own shares (#1536). Those of an order from before
// that share the whole order by running totals; DIV drops the fraction
// exactly, as domain.AllocateCents does. order_id and channel ride along for
// the reports (#1653).
const lineSharesSQL = `
	orders_in_scope AS (
		SELECT o.id, o.order_date, o.channel, o.subtotal, o.tax_inclusive,
		       (CASE WHEN o.tax_inclusive THEN o.total ELSE o.total - o.tax END) * 100 AS base,
		       (CASE WHEN o.tax_inclusive THEN o.tax ELSE 0 END) * 100 AS tax
		FROM orders o WHERE o.workspace_id = $1 AND o.status = 'fulfilled'
		  AND (o.order_date BETWEEN $2 AND $3 OR EXISTS (
		    SELECT 1 FROM sale_reversals r WHERE r.order_id = o.id AND r.reversal_date BETWEEN $2 AND $3
		  ))
	), line_shares AS (
		SELECT i.id, i.product_id, i.name, i.quantity, i.pack_units, i.unit_cost_snapshot, i.order_id, o.channel, i.tax_kind, i.tax_rate, o.order_date, o.tax,
		       -- A dish that lists ingredients (#1529) cost what they did.
		       CASE WHEN i.ingredient_cost_cents IS NOT NULL THEN i.ingredient_cost_cents + i.ingredient_estimate_cents
		            ELSE i.unit_cost_snapshot * i.quantity * i.pack_units * 100 END AS line_cost_cents,
		       -- A dish costed by the owner's estimate, not by its ingredients (#1158).
		       NOT i.stock_tracked AND i.ingredient_cost_cents IS NULL AS estimated,
		       CASE WHEN i.net_cents IS NOT NULL THEN i.net_cents + CASE WHEN o.tax_inclusive THEN i.tax_cents ELSE 0 END
		            ELSE COALESCE(DIV(o.base * SUM(i.line_total) OVER sold, NULLIF(o.subtotal, 0)), 0)
		               - COALESCE(DIV(o.base * (SUM(i.line_total) OVER sold - i.line_total), NULLIF(o.subtotal, 0)), 0) END AS share,
		       CASE WHEN o.tax_inclusive THEN i.tax_cents ELSE 0 END AS inside
		FROM orders_in_scope o JOIN order_items i ON i.order_id = o.id
		WINDOW sold AS (PARTITION BY o.id ORDER BY i.id)
	), lines AS (
		SELECT id, order_id, channel, product_id, name, quantity, pack_units, unit_cost_snapshot, line_cost_cents, estimated, order_date,
		       SUM(share) OVER alike AS base, COALESCE(SUM(inside) OVER alike, tax) AS tax,
		       SUM(share) OVER (alike ORDER BY id) - share AS lo, SUM(share) OVER (alike ORDER BY id) AS hi
		FROM line_shares WINDOW alike AS (PARTITION BY order_id, tax_kind, tax_rate)
	)`

// saleEventsCTE is one row per sold line and per returned line in the date
// range $2..$3 of workspace $1: what the executive report's top products and
// the products report (#1653) are both added up from, on the shares of
// lineSharesSQL, so a line taxed its own way counts its own net sales.
//
// A partial refund takes the difference between cumulative quantities before
// and after the return. Earlier refunds still count toward rounding when only
// a later reversal is in the report range. units counts single units (a case
// of 24 is 24). cost_cents is the cost recorded on the sale, or given back by
// the return, and NULL when it isn't known. uncosted marks a sold line with no
// recorded cost, and every return of one. made_to_order marks a dish's line
// costed by the owner's estimate (#1158), not one the books hold; a dish that
// lists its ingredients (#1529) is costed by them and isn't marked. The
// columns of events keep their order: the products report reads them by
// position.
const saleEventsCTE = `
	WITH ` + lineSharesSQL + `, returns AS (
		SELECT i.order_id, i.channel, i.product_id, i.name, r.reversal_date, -ri.quantity AS packs,
		       -ri.quantity * i.pack_units AS units, i.line_cost_cents IS NULL AS uncosted, i.quantity,
		       i.base, i.tax, i.lo, i.hi - i.lo AS share, -ri.cost_cents AS cost_cents, i.estimated,
		       SUM(ri.quantity) OVER (PARTITION BY i.id ORDER BY r.id) AS returned
		FROM lines i JOIN sale_reversal_items ri ON ri.item_id = i.id
		JOIN sale_reversals r ON r.id = ri.reversal_id
	), parts AS (
		SELECT order_id, channel, product_id, name, quantity * pack_units AS units, base, tax, lo, hi,
		       line_cost_cents AS cost_cents, TRUE AS sold, line_cost_cents IS NULL AS uncosted,
		       estimated AS made_to_order
		FROM lines WHERE order_date BETWEEN $2 AND $3
		UNION ALL -- packs is negative, so hi is below lo and the part is taken off
		SELECT order_id, channel, product_id, name, units, base, tax,
		       lo + DIV(share * returned, quantity), lo + DIV(share * (returned + packs), quantity),
		       cost_cents, FALSE, uncosted, estimated
		FROM returns WHERE reversal_date BETWEEN $2 AND $3
	), events AS (
		SELECT order_id, channel, product_id, name, units,
		       (hi - COALESCE(DIV(tax * hi, NULLIF(base, 0)), 0))
		     - (lo - COALESCE(DIV(tax * lo, NULLIF(base, 0)), 0)) AS net_cents,
		       cost_cents, sold, uncosted, made_to_order
		FROM parts
	)`

const topProductsSQL = saleEventsCTE + `
	SELECT name, SUM(units)::int, (SUM(net_cents) / 100.0)::float8 FROM events
	GROUP BY product_id, name
	ORDER BY 3 DESC, 1, product_id LIMIT 5`
