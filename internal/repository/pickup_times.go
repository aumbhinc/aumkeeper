package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
)

// PickupTimes are the times that matter to an open online pickup order:
// what the customer booked, and when it is cancelled if nobody acts
// (#530, #531).
type PickupTimes struct {
	// Slot is the time the customer booked; nil means as soon as possible.
	Slot *domain.PickupSlot
	// AcceptBy is when the order is cancelled if the store has not accepted
	// it; nil when nothing cancels it by itself.
	AcceptBy *time.Time
}

// UnacceptedDeadline is when an order placed at placed is cancelled if the
// store has not accepted it, for an order with no booked time that was
// placed before stores had their own rules (#1556).
func UnacceptedDeadline(placed time.Time) time.Time { return placed.Add(UnacceptedExpiry) }

// PickupTimesFor reads the times of a business's open pickup orders among
// orderIDs, by order ID. Finished orders and another business's orders are
// left out. AcceptBy is set only for the orders ExpireUnacceptedWith picks:
// still new, no invoice, and placed since automatic expiry went live. It
// follows the rules the order was placed under, and like the expiry waits
// for a booked time to end unless those rules say otherwise.
func PickupTimesFor(ctx context.Context, db pickupRows, workspaceID int, orderIDs []int) (map[int]PickupTimes, error) {
	out := map[int]PickupTimes{}
	if len(orderIDs) == 0 {
		return out, nil
	}
	rows, err := db.Query(ctx, `
		SELECT o.id, o.created_at, s.slot_start, s.slot_end,
		       COALESCE(p.stage, 'new') = 'new'
		       AND EXISTS (SELECT 1 FROM pickup_expiry_go_live g WHERE g.singleton AND o.created_at >= g.go_live_at)
		       AND NOT EXISTS (SELECT 1 FROM invoices i WHERE i.order_id = o.id AND i.status <> 'void'),
		       r.accept_hours, COALESCE(r.hold_booked, true)
		FROM orders o
		LEFT JOIN pickup_order_rules r ON r.order_id = o.id
		LEFT JOIN pickup_workflows p ON p.order_id = o.id
		LEFT JOIN pickup_order_slots s ON s.order_id = o.id AND s.workspace_id = o.workspace_id
		WHERE o.workspace_id = $1 AND o.id = ANY($2::bigint[]) AND o.channel = $3 AND o.status = $4`,
		workspaceID, orderIDs, domain.OrderChannelOnlinePickup, domain.OrderStatusOpen)
	if err != nil {
		return nil, fmt.Errorf("read pickup times: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var placed time.Time
		var start, end *time.Time
		var expires, hold bool
		var hours *int
		if err := rows.Scan(&id, &placed, &start, &end, &expires, &hours, &hold); err != nil {
			return nil, fmt.Errorf("read pickup times: %w", err)
		}
		var t PickupTimes
		if start != nil && end != nil {
			t.Slot = &domain.PickupSlot{Start: *start, End: *end}
		}
		if expires {
			by := UnacceptedDeadline(placed)
			if hours != nil {
				by = placed.Add(time.Duration(*hours) * time.Hour)
			}
			if hold && end != nil && end.After(by) {
				by = *end
			}
			t.AcceptBy = &by
		}
		out[id] = t
	}
	return out, rows.Err()
}

// addPickupTimes fills in the times of the queue's open orders.
func (r *PickupWorkflowRepository) addPickupTimes(ctx context.Context, workspaceID int, queue []PickupWorkflow) error {
	ids := make([]int, len(queue))
	for i, row := range queue {
		ids[i] = row.OrderID
	}
	times, err := PickupTimesFor(ctx, r.repos.DB, workspaceID, ids)
	if err != nil {
		return err
	}
	for i := range queue {
		queue[i].Times = times[queue[i].OrderID]
	}
	return nil
}
