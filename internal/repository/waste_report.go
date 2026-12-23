package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
)

// Waste lists the stock taken out as damaged, expired or lost in
// [start, end), by product, at the product's cost when each unit was taken
// out (#1117). Read-only.
//
// Stock movements keep no cost, so the cost at the time is taken from the
// product history: every change to a product's cost (a manual edit or a
// delivery's average) writes a "Cost $a → $b" line. With no cost change
// after a movement, the product's current cost is the cost at the time;
// otherwise it is the "before" figure of the first cost change after it.
// A cost of zero, or a history line that can't be read, leaves the
// product's cost unavailable rather than guessed.
func (r *reportRepository) Waste(ctx context.Context, ws int, start, end time.Time) (domain.WasteReport, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT p.id, p.name, p.sku, p.unit, -m.change, round(p.cost * 100)::bigint,
		       (SELECT e.summary FROM product_events e
		        WHERE e.workspace_id = m.workspace_id AND e.product_id = m.product_id
		          AND e.created_at > m.created_at AND e.summary LIKE 'Cost %'
		        ORDER BY e.created_at, e.id LIMIT 1)
		FROM stock_movements m
		JOIN products p ON p.workspace_id = m.workspace_id AND p.id = m.product_id
		WHERE m.workspace_id = $1 AND m.reason = $2 AND m.change < 0
		  AND m.created_at >= $3 AND m.created_at < $4
		ORDER BY lower(p.name), p.id, m.id`,
		ws, domain.StockDamaged, start, end)
	if err != nil {
		return domain.WasteReport{}, fmt.Errorf("waste movements: %w", err)
	}
	defer rows.Close()

	var out domain.WasteReport
	// Per line: how many movements had a known cost, and the reason the
	// first one without a cost gave.
	var knownMoves, unknownMoves []int
	var firstReason []string
	for rows.Next() {
		var (
			id, units   int
			name, sku   string
			unit        string
			currentCost int64
			nextChange  *string
		)
		if err := rows.Scan(&id, &name, &sku, &unit, &units, &currentCost, &nextChange); err != nil {
			return domain.WasteReport{}, fmt.Errorf("scan waste movement: %w", err)
		}
		n := len(out.Lines)
		if n == 0 || out.Lines[n-1].ProductID != id {
			out.Lines = append(out.Lines, domain.WasteLine{ProductID: id, Name: name, SKU: sku, Unit: unit})
			knownMoves, unknownMoves, firstReason = append(knownMoves, 0), append(unknownMoves, 0), append(firstReason, "")
			n++
		}
		line := &out.Lines[n-1]
		line.Units += units

		cost, known, reason := currentCost, true, ""
		if nextChange != nil {
			cost, known = domain.CostBeforeChange(*nextChange)
			if !known {
				reason = domain.WasteCostUnreadable
			}
		}
		if known && cost <= 0 {
			known, reason = false, domain.WasteNoCost
		}
		if known {
			knownMoves[n-1]++
			line.CostCents += cost * int64(units)
			continue
		}
		if unknownMoves[n-1] == 0 {
			firstReason[n-1] = reason
		}
		unknownMoves[n-1]++
	}
	if err := rows.Err(); err != nil {
		return domain.WasteReport{}, fmt.Errorf("waste movements: %w", err)
	}
	for i := range out.Lines {
		l := &out.Lines[i]
		switch {
		case unknownMoves[i] == 0:
			l.CostKnown = true
			out.CostCents += l.CostCents
		case knownMoves[i] > 0:
			l.CostCents, l.Reason = 0, domain.WasteSomeCostMissing
		default:
			l.CostCents, l.Reason = 0, firstReason[i]
		}
		if !l.CostKnown {
			out.UnknownLines++
		}
		out.Units += l.Units
	}
	return out, nil
}
