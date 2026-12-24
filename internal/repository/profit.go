package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
)

// ProfitSnapshot measures fulfilled orders using captured catalog costs.
// It is an operational estimate, not inventory-ledger or GAAP profit.
type ProfitSnapshot struct {
	RevenueCents   int64
	KnownCostCents int64
	// EstimatedCostCents is the part of KnownCostCents that is the owner's
	// estimate of made-to-order food (#1158). The books never hold it.
	EstimatedCostCents int64
	// UncountedCostCents is the part of KnownCostCents for ingredients that
	// sales used beyond the stock count (#1529), at their recorded cost. The
	// books don't hold it either, but it is no estimate of the owner's.
	UncountedCostCents int64
	MissingOrders      int64
	TotalOrders        int64
	MissingReversals   int64
}

// lineCost is what one unit of order line i cost, for reports: the cost saved
// when it was sold. For a made-to-order dish sold before the owner had put in
// an estimate it is today's estimate, from product p. That is no rewriting of
// history: it was never a recorded cost, and until it is there one dish hides
// the whole business's gross profit (#1161 review).
const lineCost = `COALESCE(i.unit_cost_snapshot, CASE WHEN NOT i.stock_tracked THEN NULLIF(p.cost, 0) END)`

// lineTotalCost is what the whole of order line i cost, for reports, in
// dollars. A dish that lists ingredients (#1529) cost what they did when it
// was sold; every other line, lineCost for each unit. NULL when not known.
const lineTotalCost = `(CASE WHEN i.ingredient_cost_cents IS NOT NULL
	THEN (i.ingredient_cost_cents + i.ingredient_estimate_cents)::numeric / 100
	ELSE (` + lineCost + `) * i.quantity * i.pack_units END)`

// lineEstimatedCost is the cost of a dish that lists no ingredients: the
// owner's estimate, which the books don't hold. NULL on every other line.
const lineEstimatedCost = `(CASE WHEN i.ingredient_cost_cents IS NULL AND NOT i.stock_tracked
	THEN (` + lineCost + `) * i.quantity * i.pack_units END)`

// GrossProfit returns no figure when any fulfilled order lacks a cost.
func (p ProfitSnapshot) GrossProfit() (int64, bool) {
	if p.MissingOrders != 0 || p.MissingReversals != 0 {
		return 0, false
	}
	return p.RevenueCents - p.KnownCostCents, true
}

// Profit reads one workspace's fulfilled orders in an inclusive date range.
func (r *dashboardRepository) Profit(ctx context.Context, ws int, from, to time.Time) (ProfitSnapshot, error) {
	return readProfit(ctx, r.repos.DB, ws, from, to)
}

func readProfit(ctx context.Context, conn db, ws int, from, to time.Time) (ProfitSnapshot, error) {
	var p ProfitSnapshot
	if ws <= 0 || from.After(to) {
		return p, fmt.Errorf("invalid profit scope or date range")
	}
	err := conn.QueryRow(ctx, `
		WITH per_order AS (
			SELECT o.id, o.total - o.tax AS revenue,
			       COALESCE(SUM(`+lineTotalCost+`), 0) AS known_cost,
			       COALESCE(SUM(`+lineEstimatedCost+`), 0) AS estimated,
			       COALESCE(SUM(i.ingredient_estimate_cents), 0) AS uncounted,
			       COUNT(i.order_id) = 0 OR COUNT(`+lineTotalCost+`) <> COUNT(i.order_id) AS incomplete
			FROM orders o
			LEFT JOIN order_items i ON i.order_id = o.id
			LEFT JOIN products p ON p.id = i.product_id AND p.workspace_id = o.workspace_id
			WHERE o.workspace_id = $1 AND o.status = 'fulfilled'
			  AND o.order_date BETWEEN $2::date AND $3::date
			GROUP BY o.id, o.total, o.tax
		), returned AS (
			SELECT x.reversal_id,
			       COALESCE(x.cost_cents, (`+lineTotalCost+` * 100 * x.quantity / i.quantity)::bigint) AS cost_cents,
			       CASE WHEN i.ingredient_cost_cents IS NULL AND NOT i.stock_tracked
			            THEN COALESCE(x.cost_cents, (`+lineTotalCost+` * 100 * x.quantity / i.quantity)::bigint) END AS estimated,
			       -- Only a void gives ingredients back; a refund keeps them used.
			       CASE WHEN COALESCE(x.cost_cents, 1) <> 0 THEN i.ingredient_estimate_cents * x.quantity / i.quantity END AS uncounted
			FROM sale_reversal_items x JOIN order_items i ON i.id = x.item_id JOIN orders o ON o.id = i.order_id
			LEFT JOIN products p ON p.id = i.product_id AND p.workspace_id = o.workspace_id
			WHERE o.workspace_id = $1
		), per_reversal AS (
			SELECT r.id, r.net_cents, COALESCE(SUM(i.cost_cents), 0) AS cost_cents,
			       COALESCE(SUM(i.estimated), 0) AS estimated,
			       COALESCE(SUM(i.uncounted), 0) AS uncounted,
			       BOOL_OR(i.cost_cents IS NULL) AS incomplete
			FROM sale_reversals r JOIN orders o ON o.id = r.order_id
			JOIN returned i ON i.reversal_id = r.id
			WHERE o.workspace_id = $1 AND o.status = 'fulfilled' AND r.reversal_date BETWEEN $2::date AND $3::date
			GROUP BY r.id
		)
		SELECT (COALESCE(SUM(revenue), 0) * 100 - (SELECT COALESCE(SUM(net_cents), 0) FROM per_reversal))::bigint,
		       (COALESCE(SUM(known_cost), 0) * 100 - (SELECT COALESCE(SUM(cost_cents), 0) FROM per_reversal))::bigint,
		       (COALESCE(SUM(estimated), 0) * 100 - (SELECT COALESCE(SUM(estimated), 0) FROM per_reversal))::bigint,
		       (COALESCE(SUM(uncounted), 0) - (SELECT COALESCE(SUM(uncounted), 0) FROM per_reversal))::bigint,
		       COUNT(*) FILTER (WHERE incomplete), COUNT(*),
		       (SELECT COUNT(*) FROM per_reversal WHERE incomplete)
		FROM per_order`, ws, from.Format("2006-01-02"), to.Format("2006-01-02")).Scan(
		&p.RevenueCents, &p.KnownCostCents, &p.EstimatedCostCents, &p.UncountedCostCents, &p.MissingOrders, &p.TotalOrders, &p.MissingReversals)
	if err != nil {
		return ProfitSnapshot{}, fmt.Errorf("profit snapshot: %w", err)
	}
	return p, nil
}

// readMissingCostProducts lists the products whose fulfilled sale lines in
// the range have no recorded cost, most lines first (#1294). Lines with no
// catalog product, or one that is no longer in this workspace, form one row
// with ProductID 0. It reads only; it never fills in a past cost.
func readMissingCostProducts(ctx context.Context, conn db, ws int, from, to time.Time) ([]domain.MissingCostProduct, bool, error) {
	if ws <= 0 || from.After(to) {
		return nil, false, fmt.Errorf("invalid missing-cost scope or date range")
	}
	rows, err := conn.Query(ctx, `
		SELECT COALESCE(p.id, 0), COALESCE(p.name, ''), COUNT(*), COALESCE(p.cost > 0, false)
		FROM (
			SELECT i.product_id, o.workspace_id
			FROM orders o
			JOIN order_items i ON i.order_id = o.id
			LEFT JOIN products p ON p.id = i.product_id AND p.workspace_id = o.workspace_id
			WHERE o.workspace_id = $1 AND o.status = 'fulfilled'
			  AND o.order_date BETWEEN $2::date AND $3::date
			  AND i.ingredient_cost_cents IS NULL AND `+lineCost+` IS NULL
			UNION ALL
			-- A dish that lists ingredients has no cost of its own to add:
			-- what is missing is an ingredient's.
			SELECT x.product_id, o.workspace_id
			FROM orders o
			JOIN order_items i ON i.order_id = o.id
			JOIN order_item_ingredients x ON x.item_id = i.id AND x.unit_cost_cents IS NULL
			WHERE o.workspace_id = $1 AND o.status = 'fulfilled'
			  AND o.order_date BETWEEN $2::date AND $3::date
		) l
		LEFT JOIN products p ON p.id = l.product_id AND p.workspace_id = l.workspace_id
		GROUP BY p.id, p.name, p.cost
		ORDER BY COUNT(*) DESC, p.id IS NULL, LOWER(COALESCE(p.name, '')), p.id
		LIMIT $4`, ws, from.Format("2006-01-02"), to.Format("2006-01-02"), domain.MissingCostLimit+1)
	if err != nil {
		return nil, false, fmt.Errorf("missing-cost products: %w", err)
	}
	defer rows.Close()
	var out []domain.MissingCostProduct
	for rows.Next() {
		var m domain.MissingCostProduct
		if err := rows.Scan(&m.ProductID, &m.Name, &m.Lines, &m.CostNow); err != nil {
			return nil, false, fmt.Errorf("scan missing-cost product: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("missing-cost products: %w", err)
	}
	more := len(out) > domain.MissingCostLimit
	if more {
		out = out[:domain.MissingCostLimit]
	}
	return out, more, nil
}
