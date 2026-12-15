package advice

// The SQL the loaders run. It lives apart from the pgx code so tests and
// the verification scripts can run the exact text.
//
// Revenue is the line total, which is after line discounts and before tax.
// Costs are unit_cost_snapshot times stock units, as the dashboard's profit
// does (repository.readProfit). Orders with any return are left out of
// per-product figures, because a return records its cost per item but its
// revenue only per order; they are counted so the answer can say so.

// ProductWindowsSQL reads every active product's sales over a window.
// $1 workspace id, $2 first date, $3 last date, $4 today (for product age).
const ProductWindowsSQL = `
WITH usable AS (
	SELECT o.id FROM orders o
	WHERE o.workspace_id = $1 AND o.status = 'fulfilled'
	  AND o.order_date BETWEEN $2::date AND $3::date
	  AND NOT EXISTS (SELECT 1 FROM sale_reversals r WHERE r.order_id = o.id)
), sold AS (
	SELECT i.product_id,
	       COUNT(*) AS lines,
	       COUNT(*) FILTER (WHERE i.unit_cost_snapshot IS NULL) AS lines_missing_cost,
	       COALESCE(SUM(i.quantity::bigint * i.pack_units), 0)::bigint AS units,
	       COALESCE(SUM(ROUND(i.line_total * 100)), 0)::bigint AS revenue_cents,
	       COALESCE(SUM(ROUND(i.unit_cost_snapshot * i.quantity * i.pack_units * 100)), 0)::bigint AS cost_cents
	FROM order_items i JOIN usable u ON u.id = i.order_id
	GROUP BY i.product_id
)
SELECT p.id, p.sku, p.name,
       COALESCE(s.lines, 0), COALESCE(s.lines_missing_cost, 0), COALESCE(s.units, 0),
       COALESCE(s.revenue_cents, 0), COALESCE(s.cost_cents, 0),
       p.stock_quantity, p.reorder_level, ROUND(p.cost * 100)::bigint,
       GREATEST(0, ($4::date - p.created_at::date))::bigint
FROM products p LEFT JOIN sold s ON s.product_id = p.id
WHERE p.workspace_id = $1 AND p.status = 'active'
ORDER BY p.id`

// ReversedOrdersSQL counts fulfilled orders in the window left out because
// of returns. $1 workspace id, $2 first date, $3 last date.
const ReversedOrdersSQL = `
SELECT COUNT(*) FROM orders o
WHERE o.workspace_id = $1 AND o.status = 'fulfilled'
  AND o.order_date BETWEEN $2::date AND $3::date
  AND EXISTS (SELECT 1 FROM sale_reversals r WHERE r.order_id = o.id)`

// ProductTotalsSQL reads one product's sales over a window, for the
// outcome ledger. $1 workspace id, $2 product id, $3 first date, $4 last
// date. The product must belong to the workspace; an order of another
// workspace can never match because orders are filtered by workspace.
const ProductTotalsSQL = `
SELECT COUNT(*), COUNT(*) FILTER (WHERE i.unit_cost_snapshot IS NULL),
       COALESCE(SUM(i.quantity::bigint * i.pack_units), 0)::bigint,
       COALESCE(SUM(ROUND(i.line_total * 100)), 0)::bigint,
       COALESCE(SUM(ROUND(i.unit_cost_snapshot * i.quantity * i.pack_units * 100)), 0)::bigint
FROM order_items i JOIN orders o ON o.id = i.order_id
JOIN products p ON p.id = i.product_id AND p.workspace_id = o.workspace_id
WHERE o.workspace_id = $1 AND i.product_id = $2 AND o.status = 'fulfilled'
  AND o.order_date BETWEEN $3::date AND $4::date
  AND NOT EXISTS (SELECT 1 FROM sale_reversals r WHERE r.order_id = o.id)`
