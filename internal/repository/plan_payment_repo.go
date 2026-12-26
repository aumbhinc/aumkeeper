package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Errors from PlanPaymentRepository.Record. Nothing is recorded when one
// is returned.
var (
	// ErrPaymentOverBalance: a payment larger than what is still owed.
	ErrPaymentOverBalance = errors.New("payment is more than the balance due")
	// ErrRefundOverPaid: a refund larger than what was paid.
	ErrRefundOverPaid = errors.New("refund is more than was paid")
	// ErrPaymentPeriods: periods missing, out of range, or different from
	// the order's first payment.
	ErrPaymentPeriods = errors.New("billing periods do not match the order")
	// ErrOrderClosed: the order was refunded in full, or (for a payment) is
	// cancelled or already activated.
	ErrOrderClosed = errors.New("the order does not take this entry")
	// ErrRefundSuperseded: a full refund of an order whose plan was since
	// extended by a later order, or changed. Refund the later order first,
	// or record a partial refund.
	ErrRefundSuperseded = errors.New("the plan changed after this order")
	// ErrRefundUntracked: a full refund of an order activated before the
	// subscription it replaced was kept, so that can't be put back.
	ErrRefundUntracked = errors.New("what this order replaced is not known")
	// ErrRefundCardPlan: a full refund of an order that replaced a card plan
	// still open in Stripe then. Stripe's events are ignored while a plan is
	// paid in person, so the card plan may have ended since.
	ErrRefundCardPlan = errors.New("this order replaced a card plan")
	// ErrPaymentKeyReused: the idempotency key belongs to another order.
	ErrPaymentKeyReused = errors.New("payment key already used for another order")
	// ErrPlanPaymentKeyChanged: the idempotency key was already recorded for
	// this order with different details, so this is not a plain retry.
	ErrPlanPaymentKeyChanged = errors.New("payment key already used with different details")
	// ErrOrderHasPayments: the order holds money, so it can't be cancelled
	// until that is refunded.
	ErrOrderHasPayments = errors.New("the order has payments to refund first")
)

// PlanPaymentRepository records money received for plan orders, and
// refunds, for AumKeeper staff (#938).
type PlanPaymentRepository interface {
	// Record saves a payment or refund in one audited transaction. A
	// payment that covers the balance activates the order, as
	// ActivateOrder does. A refund of everything paid for an activated
	// order puts back the subscription the order replaced. A partial refund
	// changes no dates. Money left on a cancelled order can still be
	// refunded. A key already recorded for the same order returns that entry with Duplicate set when the details
	// match, and ErrPlanPaymentKeyChanged when they don't.
	Record(ctx context.Context, in domain.PlanPaymentInput, today time.Time) (domain.PlanPaymentResult, error)
	// ForOrders lists each order's payments and refunds, oldest first.
	ForOrders(ctx context.Context, orderIDs []int) (map[int][]domain.PlanPayment, error)
}

type planPaymentRepository struct{ repos *Repositories }

func NewPlanPaymentRepository(r *Repositories) PlanPaymentRepository {
	return &planPaymentRepository{repos: r}
}

const paymentColumns = `id, order_id, workspace_id, kind, amount_cents, method, reference, recorded_by_email, recorded_at`

func scanPayment(row interface{ Scan(...any) error }) (domain.PlanPayment, error) {
	var p domain.PlanPayment
	err := row.Scan(&p.ID, &p.OrderID, &p.WorkspaceID, &p.Kind, &p.AmountCents, &p.Method, &p.Reference, &p.RecordedBy, &p.RecordedAt)
	return p, err
}

// netPaid is what the order has received minus what was refunded.
func netPaid(ctx context.Context, tx pgx.Tx, orderID int) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(CASE kind WHEN 'payment' THEN amount_cents ELSE -amount_cents END), 0)::int
		FROM plan_payments WHERE order_id = $1`, orderID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("plan order balance: %w", err)
	}
	return n, nil
}

// insertPlanPayment adds one ledger row and its audit event.
func insertPlanPayment(ctx context.Context, tx pgx.Tx, p domain.PlanPayment, key string) (domain.PlanPayment, error) {
	out, err := scanPayment(tx.QueryRow(ctx, `
		INSERT INTO plan_payments (order_id, workspace_id, kind, amount_cents, method, reference, idempotency_key, recorded_by_email)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING `+paymentColumns,
		p.OrderID, p.WorkspaceID, string(p.Kind), p.AmountCents, p.Method, p.Reference, key, p.RecordedBy))
	if err != nil {
		return domain.PlanPayment{}, fmt.Errorf("record plan payment: %w", err)
	}
	subject := "billing payment"
	if p.Kind == domain.PlanPaymentRefund {
		subject = "billing refund"
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO audit_events (workspace_id, actor_user_id, actor_label, subject, subject_id, action, fields)
		VALUES ($1, NULLIF(current_setting('aumkeeper.audit_actor_id', true), '')::bigint, $2, $3, $4, 'insert',
		        ARRAY['amount', 'method', 'reference'])`,
		out.WorkspaceID, out.RecordedBy, subject, out.ID); err != nil {
		return domain.PlanPayment{}, fmt.Errorf("audit plan payment: %w", err)
	}
	return out, nil
}

// recordBalancePaid records whatever is still owed on an order that was
// just activated in one step (ActivateOrder).
func recordBalancePaid(ctx context.Context, tx pgx.Tx, o domain.PlanOrder, by string) (int, error) {
	paid, err := netPaid(ctx, tx, o.ID)
	if err != nil {
		return 0, err
	}
	rest := domain.PlanOrderDueCents(o) - paid
	if rest <= 0 {
		return 0, nil
	}
	_, err = insertPlanPayment(ctx, tx, domain.PlanPayment{OrderID: o.ID, WorkspaceID: o.WorkspaceID,
		Kind: domain.PlanPaymentReceived, AmountCents: rest, Method: "other", RecordedBy: by},
		fmt.Sprintf("activate:%d", o.ID))
	return rest, err
}

type lockedOrder struct {
	workspaceID int
	status      string
	interval    domain.BillingInterval
	launch      bool
	periodsDue  *int
}

// sameEntry reports whether in repeats the recorded entry p. Who submitted
// it is not compared. An in that leaves the periods out matches any.
func (lo lockedOrder) sameEntry(p domain.PlanPayment, in domain.PlanPaymentInput) bool {
	if p.Kind != in.Kind || p.AmountCents != in.AmountCents || p.Method != in.Method || p.Reference != in.Reference {
		return false
	}
	if in.Kind != domain.PlanPaymentReceived || lo.launch || in.Periods == 0 {
		return true
	}
	return lo.periodsDue != nil && *lo.periodsDue == in.Periods
}

func (r *planPaymentRepository) Record(ctx context.Context, in domain.PlanPaymentInput, today time.Time) (domain.PlanPaymentResult, error) {
	var res domain.PlanPaymentResult
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return res, fmt.Errorf("record plan payment: %w", err)
	}
	defer tx.Rollback(ctx)

	// Lock the order first: entries for one order are recorded one at a time.
	var lo lockedOrder
	err = tx.QueryRow(ctx, `
		SELECT workspace_id, status, billing_interval, launch_offer, periods_due
		FROM plan_orders WHERE id = $1 FOR UPDATE`, in.OrderID).
		Scan(&lo.workspaceID, &lo.status, &lo.interval, &lo.launch, &lo.periodsDue)
	if errors.Is(err, pgx.ErrNoRows) {
		return res, ErrNotFound
	}
	if err != nil {
		return res, fmt.Errorf("record plan payment: %w", err)
	}

	prior, err := scanPayment(tx.QueryRow(ctx, `SELECT `+paymentColumns+` FROM plan_payments WHERE idempotency_key = $1`, in.Key))
	switch {
	case err == nil && prior.OrderID != in.OrderID:
		return res, ErrPaymentKeyReused
	case err == nil && !lo.sameEntry(prior, in):
		return res, ErrPlanPaymentKeyChanged
	case err == nil:
		res, err = loadResult(ctx, tx, in.OrderID)
		if err != nil {
			return res, err
		}
		res.Payment, res.Duplicate = prior, true
		return res, tx.Commit(ctx)
	case !errors.Is(err, pgx.ErrNoRows):
		return res, fmt.Errorf("record plan payment: %w", err)
	}

	paid, err := netPaid(ctx, tx, in.OrderID)
	if err != nil {
		return res, err
	}
	entry := domain.PlanPayment{OrderID: in.OrderID, WorkspaceID: lo.workspaceID, Kind: in.Kind,
		AmountCents: in.AmountCents, Method: in.Method, Reference: in.Reference, RecordedBy: in.RecordedBy}

	switch in.Kind {
	case domain.PlanPaymentReceived:
		if lo.status != "pending" {
			return res, ErrOrderClosed
		}
		periods := 0
		if lo.periodsDue != nil {
			periods = *lo.periodsDue
		}
		switch {
		case lo.launch:
			periods = domain.LaunchOfferMonths
		case periods == 0:
			periods = in.Periods
		case in.Periods != 0 && in.Periods != periods:
			return res, ErrPaymentPeriods
		}
		if periods < 1 || periods > 24 {
			return res, ErrPaymentPeriods
		}
		if _, err := tx.Exec(ctx, `UPDATE plan_orders SET periods_due = $2 WHERE id = $1`, in.OrderID, periods); err != nil {
			return res, fmt.Errorf("record plan payment: %w", err)
		}
		o, err := loadOrder(ctx, tx, in.OrderID)
		if err != nil {
			return res, err
		}
		due := domain.PlanOrderDueCents(o)
		if in.AmountCents > due-paid {
			return res, ErrPaymentOverBalance
		}
		if entry, err = insertPlanPayment(ctx, tx, entry, in.Key); err != nil {
			return res, err
		}
		if paid+in.AmountCents == due {
			if _, _, err := activateOrderTx(ctx, tx, in.OrderID, periods, lo.interval, in.RecordedBy, today); err != nil {
				return res, err
			}
			res.Activated = true
		}

	case domain.PlanPaymentRefund:
		// Cancelling is refused while an order holds money, but a refund
		// stays possible if one was cancelled anyway.
		if lo.status != "pending" && lo.status != "activated" && lo.status != "cancelled" {
			return res, ErrOrderClosed
		}
		if in.AmountCents > paid {
			return res, ErrRefundOverPaid
		}
		if lo.status == "activated" && in.AmountCents == paid {
			ended, err := reverseActivation(ctx, tx, in.OrderID, today)
			if err != nil {
				return res, err
			}
			res.Reversed, res.Ended = true, ended
		}
		if entry, err = insertPlanPayment(ctx, tx, entry, in.Key); err != nil {
			return res, err
		}

	default:
		return res, fmt.Errorf("record plan payment: unknown kind %q", in.Kind)
	}

	out, err := loadResult(ctx, tx, in.OrderID)
	if err != nil {
		return res, err
	}
	out.Payment, out.Activated, out.Reversed, out.Ended = entry, res.Activated, res.Reversed, res.Ended
	if err := tx.Commit(ctx); err != nil {
		return res, fmt.Errorf("record plan payment: %w", err)
	}
	return out, nil
}

// fullRefundSQL is what a full refund of the activated order o does to its
// business's subscription s: one of the domain.FullRefund values.
const fullRefundSQL = `CASE
	WHEN o.paid_through_after IS NULL THEN 'untracked'
	WHEN (s.status, s.payment_method, s.plan, s.locations, s.billing_interval, s.unit_price_cents, s.paid_through)
	     IS DISTINCT FROM ('active', 'in_person', o.plan, o.locations, o.billing_interval, o.unit_price_cents, o.paid_through_after)
	     THEN 'changed'
	WHEN o.payment_method_before = 'card' AND o.status_before IN ('active', 'past_due', 'trialing')
	     AND COALESCE(s.stripe_subscription_id, '') <> '' THEN 'card'
	WHEN o.status_before IS NULL THEN 'ends'
	ELSE 'restores' END`

// reverseActivation puts back the subscription a fully refunded order
// replaced: status, plan, locations, rate, payment method and paid-through
// day (activation never changes the trial's end). It refuses when the
// subscription is no longer the one this order set, so it can't undo a later
// order or change, or when it replaced a card plan that may have ended in
// Stripe since. It reports whether no paid or trial days remain.
func reverseActivation(ctx context.Context, tx pgx.Tx, orderID int, today time.Time) (bool, error) {
	var outcome string
	err := tx.QueryRow(ctx, `
		SELECT `+fullRefundSQL+`
		FROM subscriptions s JOIN plan_orders o ON o.workspace_id = s.workspace_id
		WHERE o.id = $1 FOR UPDATE OF s`, orderID).Scan(&outcome)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrRefundSuperseded
	}
	if err != nil {
		return false, fmt.Errorf("refund plan order: %w", err)
	}
	switch outcome {
	case domain.FullRefundUntracked:
		return false, ErrRefundUntracked
	case domain.FullRefundChanged:
		return false, ErrRefundSuperseded
	case domain.FullRefundCard:
		return false, ErrRefundCardPlan
	}
	// Without a subscription before the order there is nothing to put back:
	// the plan ends yesterday, or on its last paid day if that was earlier.
	var ended bool
	err = tx.QueryRow(ctx, `
		UPDATE subscriptions s
		SET status = COALESCE(o.status_before, 'canceled'),
		    plan = COALESCE(o.plan_before, s.plan),
		    locations = COALESCE(o.locations_before, s.locations),
		    billing_interval = COALESCE(o.billing_interval_before, s.billing_interval),
		    unit_price_cents = COALESCE(o.unit_price_cents_before, s.unit_price_cents),
		    payment_method = COALESCE(o.payment_method_before, s.payment_method),
		    paid_through = CASE WHEN o.status_before IS NULL THEN LEAST(s.paid_through, $2::date - 1)
		                        ELSE o.paid_through_before END,
		    updated_at = NOW()
		FROM plan_orders o WHERE o.id = $1 AND s.workspace_id = o.workspace_id
		RETURNING CASE s.status WHEN 'canceled' THEN true
		                        WHEN 'trialing' THEN s.trial_ends_at <= NOW()
		                        ELSE s.payment_method = 'in_person' AND COALESCE(s.paid_through < $2::date, false) END`,
		orderID, today.Format("2006-01-02")).Scan(&ended)
	if err != nil {
		return false, fmt.Errorf("refund plan order: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE plan_orders SET status = 'refunded' WHERE id = $1`, orderID); err != nil {
		return false, fmt.Errorf("refund plan order: %w", err)
	}
	return ended, nil
}

func loadOrder(ctx context.Context, tx pgx.Tx, orderID int) (domain.PlanOrder, error) {
	o, err := scanOrder(tx.QueryRow(ctx, `
		SELECT `+orderColumns+`
		FROM plan_orders o LEFT JOIN workspaces w ON w.id = o.workspace_id
		WHERE o.id = $1`, orderID))
	if err != nil {
		return domain.PlanOrder{}, fmt.Errorf("load plan order: %w", err)
	}
	return o, nil
}

// loadResult reads the order, its balance and the plan's paid-through day.
func loadResult(ctx context.Context, tx pgx.Tx, orderID int) (domain.PlanPaymentResult, error) {
	var res domain.PlanPaymentResult
	o, err := loadOrder(ctx, tx, orderID)
	if err != nil {
		return res, err
	}
	paid, err := netPaid(ctx, tx, orderID)
	if err != nil {
		return res, err
	}
	var through *time.Time
	err = tx.QueryRow(ctx, `SELECT paid_through FROM subscriptions WHERE workspace_id = $1 AND payment_method = 'in_person'`,
		o.WorkspaceID).Scan(&through)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return res, fmt.Errorf("load plan: %w", err)
	}
	res.Order, res.DueCents, res.PaidCents, res.PaidThrough = o, domain.PlanOrderDueCents(o), paid, through
	return res, nil
}

func (r *planPaymentRepository) ForOrders(ctx context.Context, orderIDs []int) (map[int][]domain.PlanPayment, error) {
	out := map[int][]domain.PlanPayment{}
	if len(orderIDs) == 0 {
		return out, nil
	}
	ids := make([]int64, len(orderIDs))
	for i, id := range orderIDs {
		ids[i] = int64(id)
	}
	rows, err := r.repos.DB.Query(ctx, `SELECT `+paymentColumns+` FROM plan_payments WHERE order_id = ANY($1) ORDER BY id`, ids)
	if err != nil {
		return nil, fmt.Errorf("list plan payments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		p, err := scanPayment(rows)
		if err != nil {
			return nil, fmt.Errorf("scan plan payment: %w", err)
		}
		out[p.OrderID] = append(out[p.OrderID], p)
	}
	return out, rows.Err()
}
