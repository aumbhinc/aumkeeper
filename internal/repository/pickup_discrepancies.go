package repository

import (
	"context"
	"fmt"
	"time"
)

// Discrepancy kinds for online pickup orders (#527, criterion 4). Each one is
// a place where an order, its stock movements and its money records do not
// agree. They are shown to staff for review. Nothing here changes an order,
// moves stock, records a payment or posts to the books.
const (
	DiscrepancyStockNotTaken       = "stock_not_taken"       // open or collected order, no net stock taken for a product line
	DiscrepancyStockNotReturned    = "stock_not_returned"    // cancelled order whose stock did not come back in full
	DiscrepancyStockReturnedTwice  = "stock_returned_twice"  // cancelled order whose stock came back more than once
	DiscrepancyNoPaymentRecord     = "no_payment_record"     // handed over: no invoice and no unpaid-handoff record
	DiscrepancyUnpaidNotInvoiced   = "unpaid_not_invoiced"   // handed over unpaid with no invoice, so nothing is in the books (#1108)
	DiscrepancyFreeNotInvoiced     = "free_not_invoiced"     // given away free and handed over with no invoice, so the goods' cost is not in the books (#1663)
	DiscrepancyBalanceAfterHandoff = "balance_after_handoff" // handed over: invoice still owes money, no unpaid-handoff record
	DiscrepancyPaidButCancelled    = "paid_but_cancelled"    // cancelled order whose invoice has money paid against it
	DiscrepancyStageMismatch       = "stage_mismatch"        // order status and pickup stage disagree
)

// PickupDiscrepancyWindow is how far back the review looks.
const PickupDiscrepancyWindow = 90 * 24 * time.Hour

// DefaultDiscrepancyLimit caps one review page.
const DefaultDiscrepancyLimit = 200

// PickupDiscrepancy is one disagreement found for one order.
type PickupDiscrepancy struct {
	OrderID, Number int
	InvoiceID       int // 0 when the finding is not about an invoice
	Kind            string
	Detail          string  // product name or pickup stage, when the kind has one
	Amount          float64 // dollars, when the kind has one
	PlacedAt        time.Time
}

// PickupDiscrepancies lists the online pickup orders of one workspace, placed
// within the window, whose stock movements, invoice and pickup stage do not
// agree. It only reads. Every table it touches is filtered by workspace. It
// returns at most limit findings, newest orders first, and truncated is true
// when more were found than limit.
func (r *PickupWorkflowRepository) PickupDiscrepancies(ctx context.Context, workspaceID int, now time.Time, limit int) (found []PickupDiscrepancy, truncated bool, err error) {
	if limit <= 0 || limit > 1000 {
		limit = DefaultDiscrepancyLimit
	}
	if now.IsZero() {
		now = time.Now()
	}
	rows, err := r.repos.DB.Query(ctx, `
		WITH po AS (
			SELECT o.id, o.number, o.status, o.total::float8 AS total, o.created_at,
			       COALESCE(p.stage, 'new') AS stage, p.unpaid_handoff_cents, p.collected_at,
			       COALESCE(i.id, 0) AS invoice_id,
			       COALESCE(i.amount, 0)::float8 AS invoice_amount,
			       COALESCE(i.amount_paid, 0)::float8 AS invoice_paid
			FROM orders o
			LEFT JOIN pickup_workflows p ON p.order_id = o.id
			LEFT JOIN invoices i ON i.order_id = o.id AND i.workspace_id = o.workspace_id AND i.status <> 'void'
			WHERE o.workspace_id = $1 AND o.channel = 'online_pickup' AND o.created_at >= $2
		), stock AS (
			SELECT po.id, po.number, po.status, po.created_at, COALESCE(pr.name, '') AS name,
			       COALESCE((SELECT SUM(m.change) FROM stock_movements m
			                 WHERE m.workspace_id = $1 AND m.order_id = po.id AND m.product_id = li.product_id
			                   AND m.reason IN ('sale', 'cancelled')), 0)::int AS net
			FROM po
			JOIN LATERAL (
				SELECT product_id FROM order_items WHERE order_id = po.id AND stock_tracked
				UNION
				SELECT x.product_id FROM order_item_ingredients x JOIN order_items oi ON oi.id = x.item_id
				WHERE oi.order_id = po.id AND x.units_taken > 0) li ON true
			LEFT JOIN products pr ON pr.id = li.product_id AND pr.workspace_id = $1
		), found AS (
			SELECT id, number, created_at, 'stock_not_taken'::text AS kind, name AS detail, 0::float8 AS amount, 0 AS invoice_id
			  FROM stock WHERE status <> 'cancelled' AND net >= 0
			UNION ALL
			SELECT id, number, created_at, 'stock_not_returned', name, 0::float8, 0
			  FROM stock WHERE status = 'cancelled' AND net < 0
			UNION ALL
			SELECT id, number, created_at, 'stock_returned_twice', name, 0::float8, 0
			  FROM stock WHERE status = 'cancelled' AND net > 0
			UNION ALL
			SELECT id, number, created_at, 'no_payment_record', '', total, 0
			  FROM po WHERE status = 'fulfilled' AND total > 0 AND invoice_id = 0 AND unpaid_handoff_cents IS NULL
			UNION ALL
			-- An invoice voided after the handoff was in the books and was taken
			-- out on purpose, so it is not listed.
			SELECT id, number, created_at, 'unpaid_not_invoiced',
			       CASE WHEN EXISTS (SELECT 1 FROM invoices v WHERE v.order_id = po.id AND v.workspace_id = $1) THEN 'void' ELSE '' END,
			       unpaid_handoff_cents::float8 / 100, 0
			  FROM po WHERE status = 'fulfilled' AND invoice_id = 0 AND unpaid_handoff_cents IS NOT NULL
			    AND NOT EXISTS (SELECT 1 FROM invoices v WHERE v.order_id = po.id AND v.workspace_id = $1 AND v.updated_at > po.collected_at)
			UNION ALL
			-- Handed over free with no live invoice: before #1663 issued their
			-- free invoice, or after a zero-amount invoice was voided before the
			-- handoff (no second one is issued). The goods left, but their
			-- cost is still counted as stock. As for unpaid_not_invoiced, an
			-- invoice voided after the handoff was taken out on purpose. A
			-- dish made to order (#1158) keeps no stock and its cost is an
			-- estimate that never enters the books, so only what the books
			-- take counts: stock lines, and a dish's ingredients taken from
			-- stock (#1529), as bookedCost reads them.
			SELECT id, number, created_at, 'free_not_invoiced',
			       CASE WHEN EXISTS (SELECT 1 FROM invoices v WHERE v.order_id = po.id AND v.workspace_id = $1) THEN 'void' ELSE '' END,
			       0::float8, 0
			  FROM po WHERE status = 'fulfilled' AND total <= 0 AND invoice_id = 0 AND unpaid_handoff_cents IS NULL
			    AND NOT EXISTS (SELECT 1 FROM invoices v WHERE v.order_id = po.id AND v.workspace_id = $1 AND v.updated_at > po.collected_at)
			    AND EXISTS (SELECT 1 FROM order_items li WHERE li.order_id = po.id AND ((li.stock_tracked AND li.unit_cost_snapshot > 0) OR li.ingredient_cost_cents > 0))
			UNION ALL
			SELECT id, number, created_at, 'balance_after_handoff', '', invoice_amount - invoice_paid, invoice_id
			  FROM po WHERE status = 'fulfilled' AND invoice_id <> 0 AND invoice_amount - invoice_paid > 0.005 AND unpaid_handoff_cents IS NULL
			UNION ALL
			SELECT id, number, created_at, 'paid_but_cancelled', '', invoice_paid, invoice_id
			  FROM po WHERE status = 'cancelled' AND invoice_id <> 0 AND invoice_paid > 0
			UNION ALL
			SELECT id, number, created_at, 'stage_mismatch', stage, 0::float8, 0
			  FROM po WHERE (status = 'fulfilled' AND stage <> 'collected')
			             OR (status = 'cancelled' AND stage <> 'declined')
			             OR (status = 'open' AND stage IN ('collected', 'declined'))
		)
		SELECT id, number, created_at, kind, detail, amount, invoice_id
		FROM found
		ORDER BY created_at DESC, id DESC, kind
		LIMIT $3`, workspaceID, now.Add(-PickupDiscrepancyWindow), limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("pickup discrepancies: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var d PickupDiscrepancy
		if err := rows.Scan(&d.OrderID, &d.Number, &d.PlacedAt, &d.Kind, &d.Detail, &d.Amount, &d.InvoiceID); err != nil {
			return nil, false, err
		}
		found = append(found, d)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(found) > limit {
		found, truncated = found[:limit], true
	}
	return found, truncated, nil
}
