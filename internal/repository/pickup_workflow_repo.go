package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

type PickupWorkflow struct {
	OrderID, Number, InvoiceID, TaskID     int
	Customer, Stage, Notice, CheckoutEmail string
	Details                                *domain.PickupDetails
	Due                                    float64
	CanNotify                              bool
	FailedMail                             int // customer emails that need a person
	PreparingAt, ReadyAt                   *time.Time
	PlacedAt                               time.Time
	Times                                  PickupTimes // of an open order
	CollectedAt                            *time.Time
	// Version is what the page sends back with an action (#524).
	Version       int
	EstimateAt    *time.Time
	DeclineReason string
	UnpaidCents   *int64 // set when handed over with money owed
	// CancelsAt is when the order is cancelled by itself if nobody acts;
	// nil when it isn't (#1556).
	CancelsAt *time.Time
	// Items is what to make or pack, such as "2 × Chicken meal (3 pc)".
	Items []string
	// Note is what the customer asked for, such as "No onions".
	Note string
	// PrepMinutes is the longest usual preparation time among the order's
	// lines (#1555), and PrepItem the line it comes from; 0 and "" when no
	// line's product has one. Read from the products now, as a suggestion.
	PrepMinutes int
	PrepItem    string
}

type PickupNotice struct {
	To, ReplyTo, Store, Address, Instructions string
	Number                                    int
}

type PickupWorkflowRepository struct {
	repos *Repositories
}

func NewPickupWorkflowRepository(repos *Repositories) *PickupWorkflowRepository {
	return &PickupWorkflowRepository{repos: repos}
}

// Queue keeps new and in-progress work visible and includes a bounded handoff history.
func (r *PickupWorkflowRepository) Queue(ctx context.Context, workspaceID int) ([]PickupWorkflow, error) {
	rows, err := r.repos.DB.Query(ctx, `
		WITH pickups AS (
			SELECT o.id, o.number, COALESCE(i.id, 0) AS invoice_id, COALESCE(t.id, 0) AS task_id,
			       COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company) AS customer,
			       CASE o.status
			         WHEN 'cancelled' THEN 'cancelled'
			         WHEN 'fulfilled' THEN 'collected'
			         ELSE COALESCE(p.stage, 'new')
			       END AS stage,
			       GREATEST(0, COALESCE(i.amount, o.total) - COALESCE(i.amount_paid, 0))::float8 AS due,
			       COALESCE(p.checkout_email <> '' AND p.notice_attempted_at IS NULL, false) AS can_notify,
			       COALESCE(
			           (SELECT CASE n.status WHEN 'accepted' THEN 'sent' WHEN 'failed' THEN 'failed'
			                                 WHEN 'suppressed' THEN '' ELSE 'queued' END
			            FROM pickup_notifications n WHERE n.order_id = o.id AND n.event = 'ready'
			            ORDER BY n.id DESC LIMIT 1),
			           p.notice_result,
			           CASE WHEN p.notice_attempted_at IS NOT NULL THEN 'attempted' ELSE '' END) AS notice,
			       (SELECT COUNT(*) FROM pickup_notifications n
			        WHERE n.order_id = o.id AND n.status = 'failed' AND n.event <> 'store_received')::int AS failed_mail,
			       p.preparing_at, p.ready_at, p.collected_at, COALESCE(p.checkout_email, '') AS checkout_email, p.pickup_details,
			       COALESCE(p.version, 0) AS version, p.estimate_at, COALESCE(p.decline_reason, '') AS decline_reason, p.unpaid_handoff_cents,
			       o.created_at, COALESCE(o.notes, '') AS notes,
			       r.accept_hours, r.hold_booked, r.collect_days, s.slot_end, rem.status AS reminder, rem.accepted_at AS reminded_at,
			       o.status = 'open' AS active,
			       row_number() OVER (PARTITION BY (o.status = 'open')
			         ORDER BY CASE WHEN o.status <> 'open' THEN o.updated_at END DESC, o.id ASC) AS position
			FROM orders o
			JOIN customers c ON c.id = o.customer_id AND c.workspace_id = o.workspace_id
			LEFT JOIN invoices i ON i.order_id = o.id AND i.workspace_id = o.workspace_id AND i.status <> 'void'
			LEFT JOIN pickup_workflows p ON p.order_id = o.id
			LEFT JOIN tasks t ON t.pickup_order_id = o.id AND t.workspace_id = o.workspace_id
			LEFT JOIN pickup_order_rules r ON r.order_id = o.id
			LEFT JOIN pickup_order_slots s ON s.order_id = o.id
			`+collectReminderJoin+`
			WHERE o.workspace_id = $1 AND o.channel = $2
		)
		SELECT id, number, invoice_id, task_id, customer, stage, due, can_notify, notice, failed_mail, preparing_at, ready_at, collected_at, checkout_email, pickup_details,
		       version, estimate_at, decline_reason, unpaid_handoff_cents, created_at,
		       -- The size, unless the line's own name already ends with it.
		       ARRAY(SELECT i.quantity || ' × ' || i.name || CASE WHEN p.variant <> '' AND right(lower(i.name), length(p.variant) + 1) <> ' ' || lower(p.variant)
		                    AND right(i.name, length(p.variant) + 2) <> '(' || p.variant || ')' THEN ' (' || p.variant || ')' ELSE '' END
		             FROM order_items i JOIN products p ON p.id = i.product_id WHERE i.order_id = pickups.id ORDER BY i.id) AS items, notes,
		       accept_hours, hold_booked, collect_days, slot_end, reminder, reminded_at,
		       prep.minutes, prep.item
		FROM pickups
		LEFT JOIN LATERAL (
		    SELECT p.prep_minutes::int AS minutes, i.name AS item
		    FROM order_items i JOIN products p ON p.id = i.product_id AND p.workspace_id = $1
		    WHERE i.order_id = pickups.id AND p.prep_minutes IS NOT NULL
		    ORDER BY p.prep_minutes DESC, i.id LIMIT 1
		) prep ON true
		WHERE position <= CASE WHEN active THEN 200 ELSE 20 END
		ORDER BY active DESC, position
	`, workspaceID, domain.OrderChannelOnlinePickup)
	if err != nil {
		return nil, fmt.Errorf("read pickup queue: %w", err)
	}
	defer rows.Close()
	var queue []PickupWorkflow
	for rows.Next() {
		var row PickupWorkflow
		var notes string
		var hours, days *int
		var hold *bool
		var slotEnd, reminded *time.Time
		var reminder, prepItem *string
		var prepMinutes *int
		if err := rows.Scan(&row.OrderID, &row.Number, &row.InvoiceID, &row.TaskID, &row.Customer, &row.Stage,
			&row.Due, &row.CanNotify, &row.Notice, &row.FailedMail, &row.PreparingAt, &row.ReadyAt, &row.CollectedAt, &row.CheckoutEmail, &row.Details,
			&row.Version, &row.EstimateAt, &row.DeclineReason, &row.UnpaidCents, &row.PlacedAt, &row.Items, &notes,
			&hours, &hold, &days, &slotEnd, &reminder, &reminded, &prepMinutes, &prepItem); err != nil {
			return nil, err
		}
		row.Note = domain.CustomerNote(notes)
		if prepMinutes != nil && prepItem != nil {
			row.PrepMinutes, row.PrepItem = *prepMinutes, *prepItem
		}
		if hours != nil && hold != nil && days != nil && row.InvoiceID == 0 {
			rules := domain.PickupRules{AcceptHours: *hours, HoldBooked: *hold, CollectDays: *days}
			switch row.Stage {
			case "new":
				at := rules.AcceptBy(row.PlacedAt, timeOrZero(slotEnd))
				row.CancelsAt = &at
			case "ready":
				row.CancelsAt = collectDeadline(rules, row.ReadyAt, slotEnd, row.CheckoutEmail, reminder, reminded)
			}
		}
		queue = append(queue, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return queue, r.addPickupTimes(ctx, workspaceID, queue)
}

// Apply reserves the one "ready" email for an order (action "notify"),
// serialized with order status changes. Stage changes go through
// Transition, which checks the version and records the step.
func (r *PickupWorkflowRepository) Apply(ctx context.Context, workspaceID, orderID int, action string) (PickupNotice, error) {
	var notice PickupNotice
	if action != "notify" {
		return notice, ErrStatusChange
	}
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return notice, err
	}
	defer tx.Rollback(ctx)
	var status string
	err = tx.QueryRow(ctx, `
		SELECT status, number FROM orders
		WHERE id = $1 AND workspace_id = $2 AND channel = $3 FOR UPDATE
	`, orderID, workspaceID, domain.OrderChannelOnlinePickup).Scan(&status, &notice.Number)
	if errors.Is(err, pgx.ErrNoRows) {
		return notice, ErrNotFound
	}
	if err != nil {
		return notice, err
	}
	if status != domain.OrderStatusOpen {
		return notice, ErrStatusChange
	}
	if _, err := tx.Exec(ctx, `INSERT INTO pickup_workflows (order_id) VALUES ($1) ON CONFLICT DO NOTHING`, orderID); err != nil {
		return notice, err
	}

	var query string
	switch action {
	case "prepare":
		query = `UPDATE pickup_workflows SET stage = 'preparing', preparing_at = COALESCE(preparing_at, NOW())
			WHERE order_id = $1 AND stage IN ('new', 'ready')`
	case "ready":
		query = `UPDATE pickup_workflows SET stage = 'ready', ready_at = NOW()
			WHERE order_id = $1 AND stage = 'preparing'`
	case "collect":
		query = `UPDATE pickup_workflows SET stage = 'collected', collected_at = NOW()
			WHERE order_id = $1 AND stage = 'ready'`
	case "notify":
		// Reserve one attempt before handing off to the mailer. An uncertain
		// mail response must never cause a second send on a retry.
		err := tx.QueryRow(ctx, `
			UPDATE pickup_workflows p SET notice_attempted_at = NOW()
			FROM orders o LEFT JOIN storefronts s ON s.workspace_id = o.workspace_id
			WHERE p.order_id = $1 AND o.id = p.order_id AND o.workspace_id = $2 AND p.stage = 'ready'
			  AND p.checkout_email <> '' AND p.notice_attempted_at IS NULL
			RETURNING p.checkout_email,
				COALESCE(p.pickup_details->>'contact_email', s.contact_email, ''),
				COALESCE(p.pickup_details->>'store_name', NULLIF(s.display_name, ''), 'the store'),
				COALESCE(p.pickup_details->>'address', ''), COALESCE(p.pickup_details->>'instructions', '')
		`, orderID, workspaceID).Scan(&notice.To, &notice.ReplyTo, &notice.Store, &notice.Address, &notice.Instructions)
		if errors.Is(err, pgx.ErrNoRows) {
			return notice, ErrStatusChange
		}
		if err != nil {
			return notice, err
		}
		// The email itself is queued with this reservation (#529).
		if n, err := EnqueuePickupMail(ctx, tx, orderID, PickupEventReady); err != nil {
			return notice, err
		} else if n == 0 {
			return notice, ErrStatusChange
		}
		return notice, tx.Commit(ctx)
	default:
		return notice, ErrStatusChange
	}

	result, err := tx.Exec(ctx, query, orderID)
	if err != nil {
		return notice, err
	}
	if result.RowsAffected() == 0 {
		return notice, ErrStatusChange
	}
	if action == "collect" {
		// Handoff records fulfillment. Invoice and tender state remain separate.
		if _, err := tx.Exec(ctx, `UPDATE orders SET status = $3, updated_at = NOW() WHERE id = $1 AND workspace_id = $2`,
			orderID, workspaceID, domain.OrderStatusFulfilled); err != nil {
			return notice, err
		}
		if _, err := EnqueuePickupMail(ctx, tx, orderID, PickupEventCollected); err != nil {
			return notice, err
		}
	}
	return notice, tx.Commit(ctx)
}

func (r *PickupWorkflowRepository) FinishNotice(ctx context.Context, workspaceID, orderID int, result string) error {
	_, err := r.repos.DB.Exec(ctx, `
		UPDATE pickup_workflows p SET notice_result = $3 FROM orders o
		WHERE o.id = p.order_id AND o.workspace_id = $1 AND o.id = $2
		  AND p.notice_attempted_at IS NOT NULL AND p.notice_result IS NULL
	`, workspaceID, orderID, result)
	return err
}

// Pickup transition contract (#524). Owners and admins act from the pickup
// queue; the store decides each step in one transaction that locks the
// order, checks the tenant and the version the page showed, and records the
// step in pickup_events:
//
//	new        -accept->  accepted    (with an estimated ready time)
//	new        -decline-> declined    (with a reason; the order is cancelled,
//	accepted   -decline-> declined     stock goes back once, the task is
//	preparing  -decline-> declined     cancelled and the customer is told;
//	ready      -decline-> declined     refused while invoiced unless the
//	                                   caller asks to reverse payments;
//	                                   a no-show decline waits for the
//	                                   grace period after "ready")
//	accepted   -prepare-> preparing
//	ready      -prepare-> preparing   (corrects a mistaken "ready")
//	preparing  -ready->   ready
//	ready      -collect-> collected   (needs a settled balance, or an
//	                                   explicit unpaid handoff with a reason
//	                                   that records the balance and
//	                                   invoices an uninvoiced order)
//
// collected and declined are terminal. Payment stays separate: collecting
// never records a payment, except when the counter takes it at the handoff
// (Payment set, #1262), in the same transaction and under the same locks. A repeated submit with the same event key
// returns the earlier result; a submit made against an older version gets
// ErrStatusChange (the page asks the person to refresh).
type PickupAction struct {
	Action          string // accept, decline, prepare, ready, collect
	Version         int    // the version the page showed
	EventKey        string // stable ID of this submit, 16 to 64 characters
	Reason          string // decline reason, or why an unpaid handoff is allowed
	EstimateMinutes int    // accept: minutes until ready, 1 to 1440
	AllowUnpaid     bool   // collect: hand over with money still owed
	// Payment, with "collect", takes the balance the page showed at the
	// counter before handing over (#1262). See PickupPayment.
	Payment *PickupPayment
	// SystemExpiry marks a decline as the automatic expiry of an unaccepted
	// order. Only ExpireUnaccepted sets it, never a request from a person.
	SystemExpiry bool
	// NoShow makes a decline the staff review of a missed pickup (#530): it
	// is allowed only for a ready order once the no-show grace period has
	// passed, and the reason is recorded as a no-show. Only with "decline".
	NoShow bool
	// NoShowGraceMinutes is the store's grace period; 0 uses the default.
	NoShowGraceMinutes int
	// ReversePayments lets a decline cancel an invoiced order: its payments
	// are reversed and its invoice voided in the same transaction, through
	// the same code staff use on the invoice page. Only with "decline".
	ReversePayments bool
	// Now is the clock for the grace check; zero is now. BusinessDay is the
	// store-local date that reversal journals, and the invoice a handoff
	// issues, post on; zero uses the business's day at Now.
	Now         time.Time
	BusinessDay time.Time
	// InvoiceDueDays is the terms of the invoice a handoff issues (#1108,
	// #1663): days from BusinessDay until it is due.
	InvoiceDueDays int
	Actor          domain.User
}

// PickupPayment is money the customer hands over at the counter. In the
// collect transaction, after the stage, version and event checks and before
// any write: the workspace is locked (drawer and invoice numbering), the
// order's invoice is issued if it has none, the balance is read under the
// invoice lock and must equal ExpectedCents (the amount the page showed),
// and the balance is recorded as one payment with the event key as its
// request key. Then the handoff finds nothing owed. Any refusal rolls back
// everything, so a failed submit writes nothing.
type PickupPayment struct {
	ExpectedCents int64     // the balance the page showed, in cents
	Method        string    // domain.PayCash or domain.PayCard
	Day           time.Time // business date: invoice issue and payment date
	DueDays       int       // invoice terms, when an invoice is issued
}

// ErrPickupBalanceChanged means the balance owed is not what the page
// showed (a payment was added or removed meanwhile). Nothing changed.
var ErrPickupBalanceChanged = errors.New("pickup balance changed since the page loaded")

// ErrPickupNoShowEarly means the order is not yet a no-show: it is not
// ready, or the grace period after "ready" has not ended. Nothing changed.
var ErrPickupNoShowEarly = errors.New("pickup grace period has not ended")

// ErrPickupUnpaid means the order still has money owed and the handoff was
// not marked as an unpaid exception. Nothing changed.
var ErrPickupUnpaid = errors.New("pickup has an outstanding balance")

// ErrPickupReason means a decline or an unpaid handoff came without a
// reason, or with one over 300 characters, or an accept without a usable
// estimate. Nothing changed.
var ErrPickupReason = errors.New("pickup action needs a reason or estimate")

// ErrPickupKeyReused means the form's event ID was already used for a
// different action on this order, so this submit came from a page that
// is out of date. Nothing changed.
var ErrPickupKeyReused = errors.New("pickup form was already used for another action")

// PickupResult is what a transition did (or did before, for a replay).
type PickupResult struct {
	Stage    string
	Version  int
	Replayed bool
}

var pickupMoves = map[string]struct {
	from []string
	to   string
}{
	"accept": {[]string{"new"}, "accepted"},
	// Any stage before the handoff, so a no-show can be declined (#530,
	// #760). Collected is final.
	"decline": {[]string{"new", "accepted", "preparing", "ready"}, "declined"},
	"prepare": {[]string{"accepted", "ready"}, "preparing"},
	"ready":   {[]string{"preparing"}, "ready"},
	"collect": {[]string{"ready"}, "collected"},
}

// Transition applies one step of the contract above.
func (r *PickupWorkflowRepository) Transition(ctx context.Context, workspaceID, orderID int, a PickupAction) (PickupResult, error) {
	move, ok := pickupMoves[a.Action]
	if !ok {
		return PickupResult{}, ErrStatusChange
	}
	if a.Action != "decline" {
		a.NoShow, a.ReversePayments = false, false
	}
	if a.Action != "collect" {
		a.Payment = nil
	}
	if a.Payment != nil {
		if a.AllowUnpaid || a.Payment.ExpectedCents <= 0 || a.Payment.Day.IsZero() ||
			(a.Payment.Method != domain.PayCash && a.Payment.Method != domain.PayCard) {
			return PickupResult{}, ErrPickupReason
		}
	}
	now := a.Now
	if now.IsZero() {
		now = time.Now()
	}
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return PickupResult{}, err
	}
	defer tx.Rollback(ctx)
	// Reversing payments, taking one and invoicing an unpaid handoff follow
	// the invoice flows' lock order: workspace, then order, then invoice.
	// Every handover may issue an invoice: an unpaid one (#1108) and a free
	// one (#1663) too.
	if a.ReversePayments || a.Payment != nil || a.Action == "collect" {
		if err := lockDrawerWorkspace(ctx, tx, workspaceID); err != nil {
			return PickupResult{}, err
		}
	} else if a.Action == "decline" {
		// Declining puts the stock back (see shareWorkspace).
		if err := shareWorkspace(ctx, tx, workspaceID); err != nil {
			return PickupResult{}, err
		}
	}

	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM orders WHERE id = $1 AND workspace_id = $2 AND channel = $3 FOR UPDATE`,
		orderID, workspaceID, domain.OrderChannelOnlinePickup).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return PickupResult{}, ErrNotFound
	}
	if err != nil {
		return PickupResult{}, err
	}
	// Checked after the tenant lookup, so another business's order is
	// always "not found", whatever else is wrong with the request.
	if len(a.EventKey) < 16 || len(a.EventKey) > 64 {
		return PickupResult{}, ErrStatusChange
	}
	a.Reason = strings.TrimSpace(a.Reason)
	switch {
	case utf8.RuneCountInString(a.Reason) > 300:
		return PickupResult{}, ErrPickupReason
	case a.Action == "decline" && !a.NoShow && a.Reason == "":
		return PickupResult{}, ErrPickupReason
	case a.Action == "accept" && (a.EstimateMinutes < 1 || a.EstimateMinutes > 1440):
		return PickupResult{}, ErrPickupReason
	case a.Action == "collect" && a.AllowUnpaid && a.Reason == "":
		return PickupResult{}, ErrPickupReason
	}
	// A repeated submit of a step that already happened returns its result.
	// The key must have been used for the same action: the forms on one
	// row share a key, so a key spent on accept and then sent with decline
	// (say, after the Back button) is refused, never reported as done.
	var prior PickupResult
	var priorAction string
	err = tx.QueryRow(ctx, `SELECT e.action, e.to_stage, p.version FROM pickup_events e JOIN pickup_workflows p ON p.order_id = e.order_id
		WHERE e.workspace_id = $1 AND e.event_key = $2 AND e.order_id = $3`, workspaceID, a.EventKey, orderID).Scan(&priorAction, &prior.Stage, &prior.Version)
	if err == nil {
		if priorAction != a.Action {
			return PickupResult{}, ErrPickupKeyReused
		}
		prior.Replayed = true
		return prior, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return PickupResult{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO pickup_workflows (order_id) VALUES ($1) ON CONFLICT DO NOTHING`, orderID); err != nil {
		return PickupResult{}, err
	}
	var stage string
	var version int
	if err := tx.QueryRow(ctx, `SELECT stage, version FROM pickup_workflows WHERE order_id = $1`, orderID).Scan(&stage, &version); err != nil {
		return PickupResult{}, err
	}
	allowed := false
	for _, from := range move.from {
		allowed = allowed || stage == from
	}
	if status != domain.OrderStatusOpen || version != a.Version || !allowed {
		return PickupResult{}, ErrStatusChange
	}

	if a.NoShow {
		// Only a ready order can be a no-show, and only after the grace
		// period; nothing is decided early, so a late guest is not penalised.
		var readyAt *time.Time
		if err := tx.QueryRow(ctx, `SELECT ready_at FROM pickup_workflows WHERE order_id = $1`, orderID).Scan(&readyAt); err != nil {
			return PickupResult{}, err
		}
		if stage != "ready" || readyAt == nil || !domain.ReviewNoShow(*readyAt, now, a.NoShowGraceMinutes, false).Due {
			return PickupResult{}, ErrPickupNoShowEarly
		}
		if a.Reason == "" {
			a.Reason = "Not collected"
		}
		a.Reason = "No-show: " + a.Reason
		if utf8.RuneCountInString(a.Reason) > 300 {
			return PickupResult{}, ErrPickupReason
		}
	}

	var estimate *time.Time
	var unpaid *int64
	switch a.Action {
	case "accept":
		at := time.Now().Add(time.Duration(a.EstimateMinutes) * time.Minute)
		estimate = &at
		_, err = tx.Exec(ctx, `UPDATE pickup_workflows SET stage = 'accepted', accepted_at = NOW(), estimate_at = $2 WHERE order_id = $1`, orderID, at)
	case "decline":
		var reverse *invoiceReversal
		if a.ReversePayments {
			day := a.BusinessDay
			if day.IsZero() {
				if day, err = businessDay(ctx, tx, workspaceID, now); err != nil {
					return PickupResult{}, err
				}
			}
			reverse = &invoiceReversal{Day: time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC), ActorID: a.Actor.ID}
		}
		if err = cancelOrderWith(ctx, tx, workspaceID, orderID, reverse); err == nil {
			if _, err = tx.Exec(ctx, `UPDATE orders SET status = $2, updated_at = NOW() WHERE id = $1`, orderID, domain.OrderStatusCancelled); err == nil {
				_, err = tx.Exec(ctx, `UPDATE pickup_workflows SET stage = 'declined', declined_at = NOW(), decline_reason = $2,
					expired_by_system_at = CASE WHEN $3 THEN NOW() END WHERE order_id = $1`, orderID, a.Reason, a.SystemExpiry)
			}
		}
	case "prepare":
		if _, err = tx.Exec(ctx, `UPDATE pickup_workflows SET stage = 'preparing', preparing_at = COALESCE(preparing_at, NOW()) WHERE order_id = $1`, orderID); err == nil {
			_, err = tx.Exec(ctx, `UPDATE tasks SET status = $3, updated_at = NOW() WHERE workspace_id = $1 AND pickup_order_id = $2 AND status = $4`,
				workspaceID, orderID, domain.TaskInProgress, domain.TaskTodo)
		}
	case "ready":
		_, err = tx.Exec(ctx, `UPDATE pickup_workflows SET stage = 'ready', ready_at = NOW() WHERE order_id = $1`, orderID)
	case "collect":
		if a.Payment != nil {
			if err = takePickupPayment(ctx, tx, workspaceID, orderID, a); err != nil {
				return PickupResult{}, err
			}
		}
		// Lock the invoice (if any) while the balance is read, so a payment
		// deleted or added concurrently cannot change what is owed between
		// this check and the handoff. Lock order is order, then invoice, as
		// in sale reversals; payment writes lock only the invoice.
		var invoiceDue *int64
		if err = tx.QueryRow(ctx, `
			SELECT GREATEST(0, ROUND((amount - amount_paid) * 100))::bigint
			FROM invoices WHERE order_id = $1 AND workspace_id = $2 AND status <> 'void'
			FOR SHARE`, orderID, workspaceID).Scan(&invoiceDue); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return PickupResult{}, err
		}
		var due int64
		if invoiceDue != nil {
			due = *invoiceDue
		} else if err = tx.QueryRow(ctx, `SELECT GREATEST(0, ROUND(total * 100))::bigint FROM orders WHERE id = $1 AND workspace_id = $2`,
			orderID, workspaceID).Scan(&due); err != nil {
			return PickupResult{}, err
		}
		if due > 0 && !a.AllowUnpaid {
			return PickupResult{}, ErrPickupUnpaid
		}
		if invoiceDue == nil {
			// No invoice: handed over unpaid (#1108), or given away free
			// (#1663), whose $0.00 invoice still records what the goods cost.
			day := a.BusinessDay
			if day.IsZero() {
				if day, err = businessDay(ctx, tx, workspaceID, now); err != nil {
					return PickupResult{}, err
				}
			}
			if _, err = issueHandoverInvoice(ctx, tx, workspaceID, orderID, day, a.InvoiceDueDays, a.Actor.ID); err != nil {
				return PickupResult{}, err
			}
		} else if due == 0 {
			// A $0.00 invoice created by hand before the handover is
			// settled now, as the handover's own is, so it never counts as
			// an overdue invoice. Nothing posts: there is nothing to pay.
			day := a.BusinessDay
			if day.IsZero() {
				if day, err = businessDay(ctx, tx, workspaceID, now); err != nil {
					return PickupResult{}, err
				}
			}
			if _, err = tx.Exec(ctx, `UPDATE invoices SET status = 'paid', paid_on = $3, updated_at = NOW()
				WHERE order_id = $1 AND workspace_id = $2 AND status = 'unpaid' AND amount = 0 AND amount_paid = 0`,
				orderID, workspaceID, time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)); err != nil {
				return PickupResult{}, fmt.Errorf("settle free invoice: %w", err)
			}
		}
		if due > 0 {
			unpaid = &due
		} else {
			a.Reason = "" // nothing owed: no exception to explain
		}
		if _, err = tx.Exec(ctx, `UPDATE pickup_workflows SET stage = 'collected', collected_at = NOW(),
			unpaid_handoff_cents = $2, unpaid_reason = $3 WHERE order_id = $1`, orderID, unpaid, a.Reason); err == nil {
			// Handoff records fulfillment. Tender state remains separate.
			if _, err = tx.Exec(ctx, `UPDATE orders SET status = $3, updated_at = NOW() WHERE id = $1 AND workspace_id = $2`,
				orderID, workspaceID, domain.OrderStatusFulfilled); err == nil {
				if _, err = tx.Exec(ctx, `UPDATE tasks SET status = $3, completed_at = COALESCE(completed_at, NOW()), updated_at = NOW()
					WHERE workspace_id = $1 AND pickup_order_id = $2 AND status IN ($4, $5, $6)`,
					workspaceID, orderID, domain.TaskDone, domain.TaskTodo, domain.TaskInProgress, domain.TaskSubmitted); err == nil {
					_, err = EnqueuePickupMail(ctx, tx, orderID, PickupEventCollected)
				}
			}
		}
	}
	if err != nil {
		return PickupResult{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE pickup_workflows SET version = version + 1 WHERE order_id = $1`, orderID); err != nil {
		return PickupResult{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO pickup_events (workspace_id, order_id, event_key, action, from_stage, to_stage, reason, estimate_at, unpaid_cents, actor_user_id, actor_label)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULLIF($10, 0), $11)`,
		workspaceID, orderID, a.EventKey, a.Action, stage, move.to, a.Reason, estimate, unpaid, a.Actor.ID, a.Actor.Email); err != nil {
		return PickupResult{}, fmt.Errorf("record pickup step: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return PickupResult{}, err
	}
	return PickupResult{Stage: move.to, Version: version + 1}, nil
}

// PickupEvent is one recorded step, for history and tests.
type PickupEvent struct {
	Action, From, To, Reason, Actor string
	UnpaidCents                     *int64
	At                              time.Time
}

// PickupHistory lists an order's recorded steps, oldest first.
func (r *PickupWorkflowRepository) PickupHistory(ctx context.Context, workspaceID, orderID int) ([]PickupEvent, error) {
	rows, err := r.repos.DB.Query(ctx, `SELECT action, from_stage, to_stage, reason, actor_label, unpaid_cents, recorded_at
		FROM pickup_events WHERE workspace_id = $1 AND order_id = $2 ORDER BY id`, workspaceID, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PickupEvent
	for rows.Next() {
		var e PickupEvent
		if err := rows.Scan(&e.Action, &e.From, &e.To, &e.Reason, &e.Actor, &e.UnpaidCents, &e.At); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// takePickupPayment records the counter payment of a paid handoff (#1262)
// inside the collect transaction. The workspace and order are locked.
func takePickupPayment(ctx context.Context, tx pgx.Tx, workspaceID, orderID int, a PickupAction) error {
	pay := a.Payment
	day := time.Date(pay.Day.Year(), pay.Day.Month(), pay.Day.Day(), 0, 0, 0, 0, time.UTC)
	var invoiceID int
	err := tx.QueryRow(ctx, `SELECT id FROM invoices WHERE order_id = $1 AND workspace_id = $2 AND status <> 'void'`,
		orderID, workspaceID).Scan(&invoiceID)
	if errors.Is(err, pgx.ErrNoRows) {
		// The balance an uninvoiced order shows is its total: check it
		// before issuing, so a stale page issues nothing.
		var total int64
		if err := tx.QueryRow(ctx, `SELECT GREATEST(0, ROUND(total * 100))::bigint FROM orders WHERE id = $1 AND workspace_id = $2`,
			orderID, workspaceID).Scan(&total); err != nil {
			return err
		}
		if total != pay.ExpectedCents {
			return ErrPickupBalanceChanged
		}
		inv, err := issueInvoiceTx(ctx, tx, workspaceID, orderID, day, day.AddDate(0, 0, pay.DueDays), a.Actor.ID)
		if err != nil {
			return err
		}
		invoiceID = inv.ID
	} else if err != nil {
		return err
	}
	status, amount, paid, err := lockInvoice(ctx, tx, workspaceID, invoiceID)
	if err != nil {
		return err
	}
	if status != domain.InvoiceStatusUnpaid || cents(amount)-cents(paid) != pay.ExpectedCents {
		return ErrPickupBalanceChanged
	}
	return recordAndPostPayment(ctx, tx, workspaceID, invoiceID, domain.InvoicePayment{
		PaidOn: day, Amount: float64(pay.ExpectedCents) / 100, Method: pay.Method,
		Note: "Paid at pickup handoff", RecordedBy: a.Actor.Email, RequestKey: a.EventKey,
	}, a.Actor.ID, a.Actor.Email)
}
