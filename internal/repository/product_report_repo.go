package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
)

// A fulfilled order with no lines is still in the executive report's sales, so
// it is kept here too (as product 0, with no known cost) and the totals agree.
const productReportSQL = saleEventsCTE + `,
	picked AS (
		SELECT e.* FROM (
			SELECT * FROM events
			UNION ALL
			SELECT o.id, o.channel, 0, '', 0, (o.total - o.tax) * 100, NULL, TRUE, TRUE, FALSE
			FROM orders o
			WHERE o.workspace_id = $1 AND o.status = 'fulfilled' AND o.order_date BETWEEN $2 AND $3
			  AND NOT EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id)
		) e WHERE $4 = '' OR e.channel = $4
	), per_product AS (
		SELECT product_id, MAX(name) AS line_name, SUM(units)::int AS units, SUM(net_cents)::bigint AS sales,
		       (COALESCE(SUM(cost_cents), 0) * 100)::bigint AS cost_hundredths,
		       BOOL_OR(cost_cents IS NULL) AS missing,
		       COALESCE(SUM(net_cents) FILTER (WHERE uncosted), 0)::bigint AS missing_sales,
		       BOOL_OR(made_to_order) AS made_to_order
		FROM picked GROUP BY product_id
	)
	SELECT s.product_id, COALESCE(p.sku, ''), COALESCE(p.name, s.line_name), s.units, s.sales,
	       s.cost_hundredths, s.missing, s.missing_sales, s.made_to_order,
	       (SELECT COUNT(DISTINCT order_id) FROM picked WHERE cost_cents IS NULL)
	FROM per_product s
	LEFT JOIN products p ON p.id = s.product_id AND p.workspace_id = $1`

func (r *reportRepository) ProductReport(ctx context.Context, ws int, from, to time.Time, channel string) (domain.ProductReport, error) {
	var out domain.ProductReport
	rows, err := r.repos.DB.Query(ctx, productReportSQL, ws, from, to, channel)
	if err != nil {
		return out, fmt.Errorf("product report: %w", err)
	}
	defer rows.Close()
	// Costs are added up in hundredths of a cent and rounded once, so the
	// total doesn't drift from the executive report's.
	var totalCost int64
	for rows.Next() {
		var p domain.ProductReportRow
		var cost, missingSales int64
		var missing bool
		if err := rows.Scan(&p.ProductID, &p.SKU, &p.Name, &p.Units, &p.SalesCents,
			&cost, &missing, &missingSales, &p.MadeToOrder, &out.MissingCostSales); err != nil {
			return out, fmt.Errorf("scan product report: %w", err)
		}
		p.CostKnown = !missing
		if p.CostKnown {
			p.CostCents = (cost + 50*sign(cost)) / 100
		} else {
			if p.ProductID == 0 {
				out.MissingCostUnlisted = true
			} else {
				out.MissingCostProducts++
			}
			out.MissingCostSalesCents += missingSales
		}
		totalCost += cost
		out.Total.Units += p.Units
		out.Total.SalesCents += p.SalesCents
		out.Total.MadeToOrder = out.Total.MadeToOrder || p.MadeToOrder
		out.Rows = append(out.Rows, p)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("product report: %w", err)
	}
	if out.Total.CostKnown = out.MissingCostProducts == 0 && !out.MissingCostUnlisted; out.Total.CostKnown {
		out.Total.CostCents = (totalCost + 50*sign(totalCost)) / 100
	}
	return out, nil
}

func sign(n int64) int64 {
	if n < 0 {
		return -1
	}
	return 1
}
