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

// ExpireResult counts what one expiry run did.
type ExpireResult struct {
	Expired int // cancelled by this run
	Skipped int // changed or invoiced since they were read; left for staff
}

// ExpireUnaccepted cancels online pickup orders that were never accepted
// within olderThan. Each one goes through the same locked decline
// transition staff use, so stock returns exactly once, the task is
// cancelled and the customer is told. Safe to run repeatedly and from
// several workers: the step key is fixed per order, the order lock
// serialises concurrent runs, and an order staff accepted, declined or
// collected first is left alone (its version or stage no longer matches).
// An order with an invoice is skipped, as for a staff decline. At most
// limit orders are handled per run (default 100).
func (r *PickupWorkflowRepository) ExpireUnaccepted(ctx context.Context, now time.Time, olderThan time.Duration, limit int) (ExpireResult, error) {
	if olderThan <= 0 {
		olderThan = UnacceptedExpiry
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := r.repos.DB.Query(ctx, `
		SELECT o.workspace_id, o.id, COALESCE(p.version, 0)
		FROM orders o LEFT JOIN pickup_workflows p ON p.order_id = o.id
		WHERE o.channel = $1 AND o.status = $2 AND COALESCE(p.stage, 'new') = 'new' AND o.created_at <= $3
		ORDER BY o.created_at, o.id LIMIT $4`,
		domain.OrderChannelOnlinePickup, domain.OrderStatusOpen, now.Add(-olderThan), limit)
	if err != nil {
		return ExpireResult{}, fmt.Errorf("find unaccepted pickups: %w", err)
	}
	type candidate struct{ ws, order, version int }
	var found []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.ws, &c.order, &c.version); err != nil {
			rows.Close()
			return ExpireResult{}, err
		}
		found = append(found, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return ExpireResult{}, err
	}

	var res ExpireResult
	reason := fmt.Sprintf("Not accepted within %d hours", int(olderThan/time.Hour))
	for _, c := range found {
		_, err := r.Transition(ctx, c.ws, c.order, PickupAction{
			Action: "decline", Version: c.version, Reason: reason,
			EventKey: fmt.Sprintf("expire-unaccepted-%d", c.order),
			Actor:    domain.User{Email: "system: expiry"},
		})
		switch {
		case err == nil:
			res.Expired++
		case errors.Is(err, ErrStatusChange), errors.Is(err, ErrOrderInvoiced), errors.Is(err, ErrNotFound):
			res.Skipped++
		default:
			return res, fmt.Errorf("expire pickup order %d: %w", c.order, err)
		}
	}
	return res, nil
}
