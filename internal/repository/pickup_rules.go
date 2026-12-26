package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// PickupRulesFor reads a store's pickup rules, or the defaults when the
// owner has not chosen any (#1556).
func PickupRulesFor(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, workspaceID int) (domain.PickupRules, error) {
	var p domain.PickupRules
	err := db.QueryRow(ctx, `SELECT accept_hours, hold_booked, collect_days, policy_note FROM storefront_pickup_rules WHERE workspace_id = $1`,
		workspaceID).Scan(&p.AcceptHours, &p.HoldBooked, &p.CollectDays, &p.Note)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.DefaultPickupRules(), nil
	}
	return p, err
}

// SavePickupRules sets the rules for orders placed from now on. Orders
// already placed keep the rules they were placed under.
func SavePickupRules(ctx context.Context, db txBeginner, workspaceID int, actor domain.User, rules domain.PickupRules) error {
	rules, err := rules.Clean()
	if err != nil {
		return err
	}
	if workspaceID <= 0 || actor.ID <= 0 {
		return domain.ErrPickupRules
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockStorefrontRow(ctx, tx, workspaceID); err != nil {
		return err
	}
	was, err := PickupRulesFor(ctx, tx, workspaceID)
	if err != nil {
		return err
	}
	if was == rules {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO storefront_pickup_rules (workspace_id, accept_hours, hold_booked, collect_days, policy_note) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (workspace_id) DO UPDATE SET accept_hours = EXCLUDED.accept_hours, hold_booked = EXCLUDED.hold_booked,
			collect_days = EXCLUDED.collect_days, policy_note = EXCLUDED.policy_note`,
		workspaceID, rules.AcceptHours, rules.HoldBooked, rules.CollectDays, rules.Note); err != nil {
		return fmt.Errorf("save pickup rules: %w", err)
	}
	var fields []string
	if was.AcceptHours != rules.AcceptHours {
		fields = append(fields, fmt.Sprintf("time to accept: %d to %d hours", was.AcceptHours, rules.AcceptHours))
	}
	if was.HoldBooked != rules.HoldBooked {
		fields = append(fields, fmt.Sprintf("hold booked orders: %t to %t", was.HoldBooked, rules.HoldBooked))
	}
	if was.CollectDays != rules.CollectDays {
		fields = append(fields, fmt.Sprintf("time to collect: %d to %d days", was.CollectDays, rules.CollectDays))
	}
	if was.Note != rules.Note {
		fields = append(fields, "cancellation note")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO audit_events (workspace_id, actor_user_id, actor_label, subject, subject_id, action, fields)
		VALUES ($1, $2, $3, 'pickup rules', $1, 'update', $4)`, workspaceID, actor.ID, actor.Email, fields); err != nil {
		return fmt.Errorf("audit pickup rules: %w", err)
	}
	return tx.Commit(ctx)
}

// keepPickupRules records the rules the new order was placed under.
func keepPickupRules(ctx context.Context, tx pgx.Tx, workspaceID, orderID int) (domain.PickupRules, error) {
	rules, err := PickupRulesFor(ctx, tx, workspaceID)
	if err != nil {
		return rules, fmt.Errorf("read pickup rules: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO pickup_order_rules (order_id, workspace_id, accept_hours, hold_booked, collect_days, policy_note) VALUES ($1, $2, $3, $4, $5, $6)`,
		orderID, workspaceID, rules.AcceptHours, rules.HoldBooked, rules.CollectDays, rules.Note); err != nil {
		return rules, fmt.Errorf("keep pickup rules: %w", err)
	}
	return rules, nil
}

// PickupDeadlines are what an order's rules mean for its customer now. A
// nil time means nothing happens by itself.
type PickupDeadlines struct {
	AcceptBy, CollectBy *time.Time
	Note                string
}

// PickupDeadlinesFor works out one order's deadlines from the rules it was
// placed under. An order with none, or with an invoice, has no deadline
// here: the first was never told one, and the second is never cancelled
// automatically.
func PickupDeadlinesFor(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, workspaceID, orderID int) (PickupDeadlines, error) {
	var rules domain.PickupRules
	var placed time.Time
	var ready, slotEnd, reminded *time.Time
	var stage, email string
	var reminder *string
	var invoiced bool
	err := db.QueryRow(ctx, `
		SELECT r.accept_hours, r.hold_booked, r.collect_days, r.policy_note, o.created_at, p.ready_at, s.slot_end,
		       CASE WHEN o.status = 'open' THEN COALESCE(p.stage, 'new') ELSE o.status END,
		       EXISTS (SELECT 1 FROM invoices i WHERE i.order_id = o.id AND i.status <> 'void'),
		       COALESCE(p.checkout_email, ''), rem.status, rem.accepted_at
		FROM pickup_order_rules r JOIN orders o ON o.id = r.order_id AND o.workspace_id = r.workspace_id
		LEFT JOIN pickup_workflows p ON p.order_id = o.id
		LEFT JOIN pickup_order_slots s ON s.order_id = o.id
		`+collectReminderJoin+`
		WHERE r.order_id = $1 AND r.workspace_id = $2`, orderID, workspaceID).Scan(
		&rules.AcceptHours, &rules.HoldBooked, &rules.CollectDays, &rules.Note, &placed, &ready, &slotEnd, &stage, &invoiced, &email, &reminder, &reminded)
	if errors.Is(err, pgx.ErrNoRows) {
		return PickupDeadlines{}, nil
	}
	if err != nil {
		return PickupDeadlines{}, fmt.Errorf("read pickup deadlines: %w", err)
	}
	d := PickupDeadlines{Note: rules.Note}
	if invoiced {
		return d, nil
	}
	switch stage {
	case "new":
		by := rules.AcceptBy(placed, timeOrZero(slotEnd))
		d.AcceptBy = &by
	case "ready":
		d.CollectBy = collectDeadline(rules, ready, slotEnd, email, reminder, reminded)
	}
	return d, nil
}

func timeOrZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// collectReminderJoin finds the reminder that counts for order o with
// workflow p, as rem: one queued since the order was last made ready. A
// reminder from an earlier time it was ready doesn't count. The release, the
// reminders and every deadline shown all read it here.
const collectReminderJoin = `LEFT JOIN LATERAL (
	SELECT n.status, n.accepted_at FROM pickup_notifications n
	WHERE n.order_id = o.id AND n.event = 'collect_reminder' AND LEAST(n.created_at, n.accepted_at) >= p.ready_at
	ORDER BY n.status = 'accepted' DESC, n.accepted_at LIMIT 1) rem ON true`

// collectDeadline is when a ready order is released, or nil when nothing
// releases it: the store keeps it, or its reminder is waiting, failed or was
// dropped, so the order stays with staff. Before the reminder has gone out,
// and in the reminder itself, the day after it counts from now.
func collectDeadline(rules domain.PickupRules, ready, slotEnd *time.Time, email string, reminder *string, accepted *time.Time) *time.Time {
	if ready == nil || email == "" {
		return nil
	}
	reminded := time.Now()
	switch {
	case reminder == nil || *reminder == PickupMailSending:
	case *reminder == PickupMailAccepted && accepted != nil:
		reminded = *accepted
	default:
		return nil
	}
	at := rules.CollectBy(*ready, timeOrZero(slotEnd), reminded)
	if at.IsZero() {
		return nil
	}
	return &at
}

// remindUncollected queues one email to each customer whose ready order
// will be released within a day, or is already past its days. The release
// waits a day after the mail server took it, so nobody loses an order they
// were not told about: the "ready" email is sent only when staff ask for it.
// An order made ready again gets a new reminder. The table holds one per
// order, so the old one is queued afresh, unless it is being sent right now:
// then the next run does it.
func (r *PickupWorkflowRepository) remindUncollected(ctx context.Context, now, floor time.Time) error {
	_, err := r.repos.DB.Exec(ctx, `
		INSERT INTO pickup_notifications (workspace_id, order_id, event, recipient, created_at)
		SELECT o.workspace_id, o.id, 'collect_reminder', p.checkout_email, $3
		FROM orders o
		JOIN pickup_workflows p ON p.order_id = o.id
		JOIN pickup_order_rules r ON r.order_id = o.id
		LEFT JOIN pickup_order_slots ps ON ps.order_id = o.id
		`+collectReminderJoin+`
		WHERE o.channel = $1 AND o.status = $2 AND o.created_at >= $4
		  AND p.stage = 'ready' AND p.checkout_email <> '' AND r.collect_days > 0
		  AND GREATEST(p.ready_at, ps.slot_end) + (r.collect_days - 1) * INTERVAL '24 hours' <= $3
		  AND NOT EXISTS (SELECT 1 FROM invoices i WHERE i.order_id = o.id AND i.status <> 'void')
		  AND rem.status IS NULL
		ORDER BY o.id LIMIT 500
		ON CONFLICT (workspace_id, order_id, event, recipient, channel) DO UPDATE
		SET status = 'pending', attempts = 0, reason = '', next_attempt_at = NOW(), lease_until = NULL, accepted_at = NULL,
		    resent_by = NULL, resent_at = NULL, created_at = EXCLUDED.created_at, updated_at = NOW()
		WHERE pickup_notifications.status <> 'sending'
		  AND LEAST(pickup_notifications.created_at, pickup_notifications.accepted_at) <
		      (SELECT p.ready_at FROM pickup_workflows p WHERE p.order_id = EXCLUDED.order_id)`, domain.OrderChannelOnlinePickup, domain.OrderStatusOpen, now, floor)
	if err != nil {
		return fmt.Errorf("remind uncollected pickups: %w", err)
	}
	return nil
}

// PickupDeadlineLabel writes a deadline for people in the store's time:
// "Thu, Dec 31 at 3:04 PM CST". It is "" for none.
func PickupDeadlineLabel(at *time.Time, loc *time.Location) string {
	if at == nil {
		return ""
	}
	return at.In(loc).Format("Mon, Jan 2 at 3:04 PM MST")
}
