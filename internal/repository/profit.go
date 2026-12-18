package repository

import (
	"context"
	"fmt"
	"time"
)

// ProfitSnapshot measures fulfilled orders using captured catalog costs.
// It is an operational estimate, not inventory-ledger or GAAP profit.
type ProfitSnapshot struct {
	RevenueCents     int64
	KnownCostCents   int64
	MissingOrders    int64
	TotalOrders      int64
	MissingReversals int64
}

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
	// A line's cost is the cost of goods its journal posted (lineCOGS), so
	// gross profit here agrees with the books to the cent (#578).
	err := conn.QueryRow(ctx, `
		WITH per_order AS (
			SELECT o.id, o.total - o.tax AS revenue,
			       COALESCE(SUM(`+lineCOGS("i")+`), 0) AS known_cost,
			       COUNT(i.order_id) = 0 OR COUNT(i.unit_cost_snapshot) <> COUNT(i.order_id) AS incomplete
			FROM orders o
			LEFT JOIN order_items i ON i.order_id = o.id
			WHERE o.workspace_id = $1 AND o.status = 'fulfilled'
			  AND o.order_date BETWEEN $2::date AND $3::date
			GROUP BY o.id, o.total, o.tax
		), per_reversal AS (
			SELECT r.id, r.net_cents, COALESCE(SUM(i.cost_cents), 0) AS cost_cents,
			       BOOL_OR(i.cost_cents IS NULL) AS incomplete
			FROM sale_reversals r JOIN orders o ON o.id = r.order_id
			JOIN sale_reversal_items i ON i.reversal_id = r.id
			WHERE o.workspace_id = $1 AND o.status = 'fulfilled' AND r.reversal_date BETWEEN $2::date AND $3::date
			GROUP BY r.id
		)
		SELECT (COALESCE(SUM(revenue), 0) * 100 - (SELECT COALESCE(SUM(net_cents), 0) FROM per_reversal))::bigint,
		       (COALESCE(SUM(known_cost), 0) - (SELECT COALESCE(SUM(cost_cents), 0) FROM per_reversal))::bigint,
		       COUNT(*) FILTER (WHERE incomplete), COUNT(*),
		       (SELECT COUNT(*) FROM per_reversal WHERE incomplete)
		FROM per_order`, ws, from.Format("2006-01-02"), to.Format("2006-01-02")).Scan(
		&p.RevenueCents, &p.KnownCostCents, &p.MissingOrders, &p.TotalOrders, &p.MissingReversals)
	if err != nil {
		return ProfitSnapshot{}, fmt.Errorf("profit snapshot: %w", err)
	}
	return p, nil
}
