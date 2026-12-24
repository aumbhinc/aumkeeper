package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// UnacceptedExpiry is how long an online pickup order may wait for staff to
// accept or decline it before it is cancelled and its stock returns, when
// the order carries no rules of its own: it was placed before stores could
// set them (#1556).
const UnacceptedExpiry = 48 * time.Hour

// ExpireEventKeyPrefix starts the step key of every expiry, so a repeated
// run reuses the same key per order. It is only an idempotency key: whether
// an order was expired by the system is recorded in
// pickup_workflows.expired_by_system_at, which no request can set.
const ExpireEventKeyPrefix = "expire-unaccepted-"

// releaseEventKeyPrefix is the same for a ready order nobody collected.
const releaseEventKeyPrefix = "expire-uncollected-"

// Caps on one run. A run cancels at most MaxPerRun orders (default
// DefaultExpireMaxPerRun) and looks at no more than three times that many
// candidates, so failing or skipped orders cannot make it loop on.
const (
	DefaultExpireMaxPerRun = 50
	HardExpireMaxPerRun    = 1000
)

// ExpireResult counts what one expiry run did.
type ExpireResult struct {
	Expired int  // cancelled by this run
	Skipped int  // changed or invoiced since they were read; left for staff
	Failed  int  // could not be cancelled; the first error is returned
	Capped  bool // stopped at the per-run cap; the rest wait for the next run
}

// ExpireOptions controls one expiry run.
type ExpireOptions struct {
	Now       time.Time
	OlderThan time.Duration // for orders without rules of their own; default UnacceptedExpiry
	BatchSize int           // rows read at a time, default 100, at most 500
	MaxPerRun int           // orders cancelled per run, default 50, at most 1000
	// GoLive, when set, excludes every order placed before it: only orders
	// created at or after GoLive can expire. The scheduler always sets it.
	GoLive time.Time
}

// PickupExpiryGoLive returns the moment automatic expiry was switched on
// (recorded once by its migration). ok is false if it is not recorded.
func (r *PickupWorkflowRepository) PickupExpiryGoLive(ctx context.Context) (at time.Time, ok bool, err error) {
	err = r.repos.DB.QueryRow(ctx, `SELECT go_live_at FROM pickup_expiry_go_live WHERE singleton`).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read pickup expiry go-live: %w", err)
	}
	return at, true, nil
}

// ExpireUnaccepted runs ExpireUnacceptedWith with no go-live floor and the
// hard cap per run. It is for tests and one-off use; the scheduler always
// goes through ExpireUnacceptedWith with the recorded go-live time.
func (r *PickupWorkflowRepository) ExpireUnaccepted(ctx context.Context, now time.Time, olderThan time.Duration, limit int) (ExpireResult, error) {
	return r.ExpireUnacceptedWith(ctx, ExpireOptions{Now: now, OlderThan: olderThan, BatchSize: limit, MaxPerRun: HardExpireMaxPerRun})
}

// ExpireUnacceptedWith cancels online pickup orders that were never
// accepted within the time their store allowed (OlderThan for an order
// without rules), and ready orders that were not collected within the days
// their store keeps them (#1556), at least a day after the customer was
// reminded. Only orders placed at or after GoLive are
// touched, each under the rules it was placed with. Each one
// goes through the same locked decline transition staff use, so stock
// returns exactly once, the task is cancelled and the customer is told.
// Safe to run repeatedly and from several workers: the step key is fixed per
// order, the order lock serialises concurrent runs, and an order staff
// accepted, declined or collected first is left alone (its version or stage
// no longer matches). Orders with an invoice are never candidates, as for a
// staff decline. An order booked for a pickup time is not a candidate until
// that time has ended, however long ago it was placed: customers can book a
// week ahead (#1520). The store can turn that hold off. A run cancels at most MaxPerRun orders. One failing order
// does not stop the others: the first error is returned after the run.
func (r *PickupWorkflowRepository) ExpireUnacceptedWith(ctx context.Context, o ExpireOptions) (ExpireResult, error) {
	now, olderThan, limit := o.Now, o.OlderThan, o.BatchSize
	if now.IsZero() {
		now = time.Now()
	}
	if olderThan <= 0 {
		olderThan = UnacceptedExpiry
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	maxRun := o.MaxPerRun
	if maxRun <= 0 {
		maxRun = DefaultExpireMaxPerRun
	}
	if maxRun > HardExpireMaxPerRun {
		maxRun = HardExpireMaxPerRun
	}
	floor := o.GoLive
	var res ExpireResult
	// A failed reminder never stops the expiry: an order that was not
	// reminded is not released.
	firstErr := r.remindUncollected(ctx, now, floor)
	// Walk the candidates in batches by (created_at, id), so orders that are
	// skipped or fail never hold back the ones behind them, however many
	// there are. A failure is kept and returned at the end.
	var afterAt time.Time
	afterID := 0
	for {
		rows, err := r.repos.DB.Query(ctx, `
			SELECT o.workspace_id, o.id, COALESCE(p.version, 0), o.created_at, COALESCE(p.stage, 'new') = 'ready',
			       COALESCE(r.accept_hours, $3::bigint / 3600)::int, COALESCE(r.collect_days, 0)::int
			FROM orders o
			LEFT JOIN pickup_workflows p ON p.order_id = o.id
			LEFT JOIN pickup_order_rules r ON r.order_id = o.id
			LEFT JOIN pickup_order_slots ps ON ps.order_id = o.id
			WHERE o.channel = $1 AND o.status = $2 AND o.created_at >= $7
			  AND (o.created_at, o.id) > ($4, $5)
			  AND NOT EXISTS (SELECT 1 FROM invoices i WHERE i.order_id = o.id AND i.status <> 'void')
			  AND CASE COALESCE(p.stage, 'new')
			      WHEN 'new' THEN o.created_at + COALESCE(r.accept_hours * 3600, $3::bigint) * INTERVAL '1 second' <= $8
			           AND (ps.slot_end IS NULL OR ps.slot_end <= $8 OR NOT COALESCE(r.hold_booked, true))
			      WHEN 'ready' THEN r.collect_days > 0
			           AND GREATEST(p.ready_at, ps.slot_end) + r.collect_days * INTERVAL '24 hours' <= $8
			           AND EXISTS (SELECT 1 FROM pickup_notifications n WHERE n.order_id = o.id AND n.event = 'collect_reminder'
			                       AND n.created_at <= $8 - INTERVAL '24 hours')
			      ELSE false END
			ORDER BY o.created_at, o.id LIMIT $6`,
			domain.OrderChannelOnlinePickup, domain.OrderStatusOpen, int64(olderThan/time.Second), afterAt, afterID, limit, floor, now)
		if err != nil {
			return res, fmt.Errorf("find unaccepted pickups: %w", err)
		}
		type candidate struct {
			ws, order, version int
			at                 time.Time
			ready              bool
			rules              domain.PickupRules
		}
		var found []candidate
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.ws, &c.order, &c.version, &c.at, &c.ready, &c.rules.AcceptHours, &c.rules.CollectDays); err != nil {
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
			if res.Expired >= maxRun || res.Expired+res.Skipped+res.Failed >= 3*maxRun {
				res.Capped = true
				return res, firstErr
			}
			reason := fmt.Sprintf("Not accepted within %d hours", c.rules.AcceptHours)
			key := ExpireEventKeyPrefix
			if c.ready {
				reason, key = "Not collected within "+c.rules.Days(), releaseEventKeyPrefix
			}
			_, err := r.Transition(ctx, c.ws, c.order, PickupAction{
				Action: "decline", Version: c.version, Reason: reason,
				EventKey: fmt.Sprintf("%s%d", key, c.order),
				Actor:    domain.User{Email: "system: expiry"}, SystemExpiry: true,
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
