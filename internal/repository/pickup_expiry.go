package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
)

// UnacceptedExpiry is how long an online pickup order may wait for staff to
// accept or decline it before it is cancelled and its stock returns. It is
// the owner's provisional standard (15 Dec 2026, #527); per-store settings
// come later.
const UnacceptedExpiry = 48 * time.Hour

// ExpireEventKeyPrefix starts the step key of every expiry; the customer's
// cancellation email uses it to say the store did not confirm in time.
const ExpireEventKeyPrefix = "expire-unaccepted-"

// ExpireResult counts what one expiry run did.
type ExpireResult struct {
	Expired int // cancelled by this run
	Skipped int // changed or invoiced since they were read; left for staff
	Failed  int // could not be cancelled; the first error is returned
}

// ExpireUnaccepted cancels online pickup orders that were never accepted
// within olderThan. Each one goes through the same locked decline
// transition staff use, so stock returns exactly once, the task is
// cancelled and the customer is told. Safe to run repeatedly and from
// several workers: the step key is fixed per order, the order lock
// serialises concurrent runs, and an order staff accepted, declined or
// collected first is left alone (its version or stage no longer matches).
// Orders with an invoice are never candidates, as for a staff decline.
// limit is the batch size (default 100); a run works through every batch.
// One failing order does not stop the others: the first error is returned
// after the run. NOT SCHEDULED: the first run would cancel and email every
// old unaccepted order, which needs the owner's decision (see PR #829).
func (r *PickupWorkflowRepository) ExpireUnaccepted(ctx context.Context, now time.Time, olderThan time.Duration, limit int) (ExpireResult, error) {
	if olderThan <= 0 {
		olderThan = UnacceptedExpiry
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var res ExpireResult
	var firstErr error
	reason := fmt.Sprintf("Not accepted within %d hours", int(olderThan/time.Hour))
	cutoff := now.Add(-olderThan)
	// Walk the candidates in batches by (created_at, id), so orders that are
	// skipped or fail never hold back the ones behind them, however many
	// there are. A failure is kept and returned at the end.
	var afterAt time.Time
	afterID := 0
	for {
		rows, err := r.repos.DB.Query(ctx, `
			SELECT o.workspace_id, o.id, COALESCE(p.version, 0), o.created_at
			FROM orders o LEFT JOIN pickup_workflows p ON p.order_id = o.id
			WHERE o.channel = $1 AND o.status = $2 AND COALESCE(p.stage, 'new') = 'new' AND o.created_at <= $3
			  AND (o.created_at, o.id) > ($4, $5)
			  AND NOT EXISTS (SELECT 1 FROM invoices i WHERE i.order_id = o.id AND i.status <> 'void')
			ORDER BY o.created_at, o.id LIMIT $6`,
			domain.OrderChannelOnlinePickup, domain.OrderStatusOpen, cutoff, afterAt, afterID, limit)
		if err != nil {
			return res, fmt.Errorf("find unaccepted pickups: %w", err)
		}
		type candidate struct {
			ws, order, version int
			at                 time.Time
		}
		var found []candidate
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.ws, &c.order, &c.version, &c.at); err != nil {
				rows.Close()
				return res, err
			}
			found = append(found, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return res, err
		}
		for _, c := range found {
			_, err := r.Transition(ctx, c.ws, c.order, PickupAction{
				Action: "decline", Version: c.version, Reason: reason,
				EventKey: fmt.Sprintf("%s%d", ExpireEventKeyPrefix, c.order),
				Actor:    domain.User{Email: "system: expiry"},
			})
			switch {
			case err == nil:
				res.Expired++
			case errors.Is(err, ErrStatusChange), errors.Is(err, ErrOrderInvoiced), errors.Is(err, ErrNotFound):
				res.Skipped++
			case ctx.Err() != nil:
				return res, ctx.Err()
			default:
				res.Failed++
				if firstErr == nil {
					firstErr = fmt.Errorf("expire pickup order %d: %w", c.order, err)
				}
			}
		}
		if len(found) < limit {
			return res, firstErr
		}
		last := found[len(found)-1]
		afterAt, afterID = last.at, last.order
	}
}
