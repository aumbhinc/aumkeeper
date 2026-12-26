package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// SubscriptionRepository stores each workspace's plan and Stripe link.
type SubscriptionRepository interface {
	// Get returns a workspace's subscription (ErrNotFound if none).
	Get(ctx context.Context, workspaceID int) (domain.Subscription, error)
	// SetStripeCustomer links a workspace to its Stripe customer. It
	// creates the row if the workspace has none yet.
	SetStripeCustomer(ctx context.Context, workspaceID int, customerID string) error
	// ProcessStripeEvent commits the receipt and any subscription changes together.
	// The callback runs once per event, serialized with other events for this subscription.
	ProcessStripeEvent(ctx context.Context, id, eventType, subscriptionID string, apply func(StripeEventStore) error) error
	ReserveStripeCheckout(ctx context.Context, workspaceID int, priceID string, quantity int, now time.Time) (StripeCheckoutAttempt, error)

	// CreateOrder saves an order for a plan paid in person. It returns
	// ErrOrderPending if the workspace already has an open order.
	CreateOrder(ctx context.Context, o domain.PlanOrder) (domain.PlanOrder, error)
	// PendingOrder returns the workspace's open order (ErrNotFound if none).
	PendingOrder(ctx context.Context, workspaceID int) (domain.PlanOrder, error)
	// CancelOrder cancels the workspace's open order (ErrNotFound if none).
	// It returns ErrOrderHasPayments while money recorded on the order has
	// not been refunded (#938).
	CancelOrder(ctx context.Context, workspaceID, orderID int) error
	// Orders lists orders from every workspace, newest first, with the
	// workspace's name: open ones only when pendingOnly.
	Orders(ctx context.Context, pendingOnly bool, limit int) ([]domain.PlanOrder, error)
	// ActivateOrder marks an open order paid for the given periods and puts its
	// workspace on that plan through the end of the purchased periods
	// (counted on from the current paid-through day, if later than
	// today). It returns ErrNotFound if the order is not open.
	// A launch offer order always activates LaunchOfferMonths. When earlier
	// payments fixed the order's periods, other periods return
	// ErrPaymentPeriods.
	ActivateOrder(ctx context.Context, orderID, periods int, interval domain.BillingInterval, by string, today time.Time) (domain.PlanOrder, time.Time, error)
	// LaunchOffer reports the first-year start fee and whether the
	// workspace may claim one. CreateOrder claims it for an order with
	// LaunchOffer set, or places a normal order if it is no longer open.
	LaunchOffer(ctx context.Context, workspaceID int) (domain.LaunchOffer, error)
}

// StripeEventStore reads and updates a customer inside the webhook transaction.
type StripeEventStore interface {
	LockCustomer(ctx context.Context, customerID string) (int, domain.Subscription, error)
	SaveSubscription(ctx context.Context, workspaceID int, sub domain.Subscription) error
}

// ErrOrderPending means the workspace already has an open plan order.
var ErrOrderPending = errors.New("an order is already open")

// effectiveStatus is the SQL for a subscription's status (table alias a)
// at now (a SQL timestamptz): an in-person plan whose paid days are over
// is past due for domain.InPersonGrace, then canceled.
func effectiveStatus(a, now string) string {
	end := "((" + a + ".paid_through + 1)::timestamp AT TIME ZONE 'UTC')"
	return "(CASE WHEN " + a + ".status = 'active' AND " + a + ".payment_method = 'in_person'" +
		" AND " + a + ".paid_through IS NOT NULL AND " + now + " >= " + end +
		" THEN CASE WHEN " + now + " >= " + end + " + INTERVAL '14 days' THEN 'canceled' ELSE 'past_due' END" +
		" ELSE " + a + ".status END)"
}

// EffectiveStatusSQL is effectiveStatus for other packages' queries, so a
// lapsed in-person plan reads as past due or canceled everywhere (#1192).
func EffectiveStatusSQL(alias, now string) string { return effectiveStatus(alias, now) }

type subscriptionRepository struct{ repos *Repositories }

func NewSubscriptionRepository(r *Repositories) SubscriptionRepository {
	return &subscriptionRepository{repos: r}
}

func (r *subscriptionRepository) Get(ctx context.Context, workspaceID int) (domain.Subscription, error) {
	var s domain.Subscription
	var trialEnds *time.Time
	err := r.repos.DB.QueryRow(ctx, `
		SELECT `+effectiveStatus("sub", "NOW()")+`, plan, trial_ends_at,
		       COALESCE(stripe_customer_id, ''), COALESCE(stripe_subscription_id, ''),
		       locations, payment_method, paid_through, billing_interval, unit_price_cents
		FROM subscriptions sub WHERE workspace_id = $1`, workspaceID,
	).Scan(&s.Status, &s.Plan, &trialEnds, &s.StripeCustomerID, &s.StripeSubscriptionID,
		&s.Locations, &s.PaymentMethod, &s.PaidThrough, &s.Rate.Interval, &s.Rate.UnitCents)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Subscription{}, ErrNotFound
	}
	if err != nil {
		return domain.Subscription{}, fmt.Errorf("get subscription: %w", err)
	}
	if trialEnds != nil {
		s.TrialEndsAt = *trialEnds
	}
	return s, nil
}

func (r *subscriptionRepository) SetStripeCustomer(ctx context.Context, workspaceID int, customerID string) error {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `
		INSERT INTO subscriptions (workspace_id, status, plan, trial_ends_at, stripe_customer_id)
		SELECT id, 'trialing', 'trial', created_at + $3::interval, $2 FROM workspaces WHERE id = $1
		ON CONFLICT (workspace_id) DO UPDATE
		SET stripe_customer_id = EXCLUDED.stripe_customer_id, updated_at = NOW()`,
		workspaceID, customerID, domain.TrialLength)
	if err != nil {
		return fmt.Errorf("set stripe customer: %w", err)
	}
	return tx.Commit(ctx)
}

func (r *subscriptionRepository) ProcessStripeEvent(ctx context.Context, id, eventType, subscriptionID string, apply func(StripeEventStore) error) error {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `INSERT INTO stripe_events (id, type) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING`, id, eventType)
	if err != nil {
		return fmt.Errorf("record stripe event: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	// Serialize the provider read and write so a concurrent event cannot apply
	// a snapshot fetched before the event that most recently updated the row.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('stripe-subscription:' || $1, 0))`, subscriptionID); err != nil {
		return fmt.Errorf("lock stripe subscription: %w", err)
	}
	if err := apply(stripeEventTx{tx: tx}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type stripeEventTx struct{ tx pgx.Tx }

func (t stripeEventTx) LockCustomer(ctx context.Context, customerID string) (int, domain.Subscription, error) {
	var workspaceID int
	var sub domain.Subscription
	err := t.tx.QueryRow(ctx, `
		SELECT workspace_id, `+effectiveStatus("s", "NOW()")+`, plan, locations, payment_method,
		       COALESCE(stripe_subscription_id, ''), billing_interval, unit_price_cents
		FROM subscriptions s WHERE stripe_customer_id = $1 FOR UPDATE`, customerID).
		Scan(&workspaceID, &sub.Status, &sub.Plan, &sub.Locations, &sub.PaymentMethod,
			&sub.StripeSubscriptionID, &sub.Rate.Interval, &sub.Rate.UnitCents)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, domain.Subscription{}, ErrNotFound
	}
	return workspaceID, sub, err
}

func (t stripeEventTx) SaveSubscription(ctx context.Context, workspaceID int, sub domain.Subscription) error {
	var trialEnd *time.Time
	if !sub.TrialEndsAt.IsZero() {
		trialEnd = &sub.TrialEndsAt
	}
	// The first accepted event for a new subscription consumes its checkout.
	// Replays and updates for the same subscription leave later attempts alone.
	if _, err := t.tx.Exec(ctx, `
		DELETE FROM stripe_checkout_attempts a USING subscriptions s
		WHERE a.workspace_id = $1 AND s.workspace_id = a.workspace_id
		  AND s.stripe_subscription_id IS DISTINCT FROM $2`, workspaceID, sub.StripeSubscriptionID); err != nil {
		return err
	}
	_, err := t.tx.Exec(ctx, `
		UPDATE subscriptions
		SET status = $2, plan = $3, stripe_subscription_id = $4, locations = $5,
		    billing_interval = $6, unit_price_cents = $7, trial_ends_at = COALESCE($8, trial_ends_at),
		    payment_method = 'card', paid_through = NULL, updated_at = NOW()
		WHERE workspace_id = $1`, workspaceID, sub.Status, sub.Plan, sub.StripeSubscriptionID,
		sub.Locations, sub.Rate.Interval, sub.Rate.UnitCents, trialEnd)
	return err
}

const orderColumns = `o.id, o.workspace_id, COALESCE(w.name, ''), o.plan, o.locations,
	o.contact_name, o.contact_phone, o.notes, o.status, COALESCE(o.created_by, 0),
	o.created_by_email, o.created_at, COALESCE(o.weeks_paid, o.months_paid, 0), o.activated_at, o.activated_by_email,
	o.billing_interval, o.unit_price_cents, o.launch_offer, o.start_fee_cents, COALESCE(o.periods_due, 0),
	COALESCE((SELECT ` + fullRefundSQL + ` FROM subscriptions s WHERE s.workspace_id = o.workspace_id), 'changed'),
	COALESCE(w.currency, '')`

func scanOrder(row interface{ Scan(...any) error }) (domain.PlanOrder, error) {
	var o domain.PlanOrder
	err := row.Scan(&o.ID, &o.WorkspaceID, &o.WorkspaceName, &o.Plan, &o.Locations,
		&o.ContactName, &o.ContactPhone, &o.Notes, &o.Status, &o.CreatedBy,
		&o.CreatedByEmail, &o.CreatedAt, &o.PeriodsPaid, &o.ActivatedAt, &o.ActivatedBy,
		&o.Rate.Interval, &o.Rate.UnitCents, &o.LaunchOffer, &o.StartFeeCents, &o.PeriodsDue, &o.FullRefund, &o.WorkspaceCurrency)
	return o, err
}

func (r *subscriptionRepository) CreateOrder(ctx context.Context, o domain.PlanOrder) (domain.PlanOrder, error) {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.PlanOrder{}, err
	}
	defer tx.Rollback(ctx)
	if o.LaunchOffer {
		// Claims are serialized so one business can't open two first-year orders.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, launchOfferLock, o.WorkspaceID); err != nil {
			return domain.PlanOrder{}, fmt.Errorf("lock launch offer: %w", err)
		}
		offer, err := launchOffer(ctx, tx, o.WorkspaceID, time.Now())
		if err != nil {
			return domain.PlanOrder{}, err
		}
		if !offer.Eligible {
			o.LaunchOffer = false
		}
		o.StartFeeCents = offer.FeeCents
	}
	if !o.LaunchOffer {
		o.StartFeeCents = 0
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO plan_orders (workspace_id, plan, locations, contact_name, contact_phone, notes,
		                         created_by, created_by_email, billing_interval, unit_price_cents,
		                         launch_offer, start_fee_cents)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12
		WHERE NOT EXISTS (SELECT 1 FROM plan_orders WHERE workspace_id = $1 AND status = 'pending')
		RETURNING id, status, created_at
	`, o.WorkspaceID, o.Plan, o.Locations, o.ContactName, o.ContactPhone, o.Notes,
		nullIfZero(o.CreatedBy), o.CreatedByEmail, o.Rate.Interval, o.Rate.UnitCents,
		o.LaunchOffer, o.StartFeeCents).Scan(&o.ID, &o.Status, &o.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PlanOrder{}, ErrOrderPending
	}
	if err != nil {
		return domain.PlanOrder{}, fmt.Errorf("create plan order: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.PlanOrder{}, err
	}
	return o, nil
}

func (r *subscriptionRepository) PendingOrder(ctx context.Context, workspaceID int) (domain.PlanOrder, error) {
	o, err := scanOrder(r.repos.DB.QueryRow(ctx, `
		SELECT `+orderColumns+`
		FROM plan_orders o LEFT JOIN workspaces w ON w.id = o.workspace_id
		WHERE o.workspace_id = $1 AND o.status = 'pending'`, workspaceID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PlanOrder{}, ErrNotFound
	}
	if err != nil {
		return domain.PlanOrder{}, fmt.Errorf("pending plan order: %w", err)
	}
	return o, nil
}

func (r *subscriptionRepository) CancelOrder(ctx context.Context, workspaceID, orderID int) error {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Lock the order before reading its payments, as recording one does, so
	// a payment that arrives at the same time is never left behind.
	var id int
	err = tx.QueryRow(ctx, `
		SELECT id FROM plan_orders
		WHERE id = $1 AND workspace_id = $2 AND status = 'pending' FOR UPDATE`, orderID, workspaceID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("cancel plan order: %w", err)
	}
	paid, err := netPaid(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if paid > 0 {
		return ErrOrderHasPayments
	}
	if _, err := tx.Exec(ctx, `UPDATE plan_orders SET status = 'cancelled' WHERE id = $1`, orderID); err != nil {
		return fmt.Errorf("cancel plan order: %w", err)
	}
	return tx.Commit(ctx)
}

func (r *subscriptionRepository) Orders(ctx context.Context, pendingOnly bool, limit int) ([]domain.PlanOrder, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT `+orderColumns+`
		FROM plan_orders o LEFT JOIN workspaces w ON w.id = o.workspace_id
		WHERE NOT $1 OR o.status = 'pending'
		ORDER BY o.status <> 'pending', o.created_at DESC, o.id DESC
		LIMIT $2`, pendingOnly, limit)
	if err != nil {
		return nil, fmt.Errorf("list plan orders: %w", err)
	}
	defer rows.Close()
	var out []domain.PlanOrder
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, fmt.Errorf("scan plan order: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// paidThroughFrom is the SQL for the last day covered by $2 months and $3 weeks
// of service that starts on the day start gives. A month runs to the day before
// the same day next month (1 March through 31 March). When that day does not
// exist, as for 31 January, the period runs to the end of the shorter month
// (28 February), so a renewal starts on the 1st and keeps whole months from then.
// Weeks run seven days each (start Monday, end the Sunday after).
func paidThroughFrom(start string) string {
	return `(SELECT CASE WHEN $2::int > 0 AND EXTRACT(DAY FROM d.finish) < EXTRACT(DAY FROM d.start)
	                    THEN d.finish ELSE d.finish - 1 END
	         FROM (SELECT (` + start + `)::date AS start,
	                      ((` + start + `)::date + make_interval(months => $2::int, weeks => $3::int))::date AS finish) d)`
}

// activateOrderTx marks an open order paid for the given periods inside tx
// and puts its workspace on that plan (see ActivateOrder). It also keeps
// the subscription it replaces, so a full refund can restore it.
func activateOrderTx(ctx context.Context, tx pgx.Tx, orderID, periods int, interval domain.BillingInterval, by string, today time.Time) (domain.PlanOrder, time.Time, error) {
	// Lock the order, then the plan (the order refunds use), so what is
	// kept for a later refund is what this activation replaces.
	var workspaceID int
	var periodsDue *int
	err := tx.QueryRow(ctx, `
		SELECT workspace_id, CASE WHEN launch_offer THEN NULL ELSE periods_due END
		FROM plan_orders WHERE id = $1 AND status = 'pending' AND billing_interval = $2 FOR UPDATE`,
		orderID, interval).Scan(&workspaceID, &periodsDue)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PlanOrder{}, time.Time{}, ErrNotFound
	}
	if err != nil {
		return domain.PlanOrder{}, time.Time{}, fmt.Errorf("activate plan order: %w", err)
	}
	// Payments already recorded were taken toward this many periods.
	if periodsDue != nil && *periodsDue != periods {
		return domain.PlanOrder{}, time.Time{}, ErrPaymentPeriods
	}
	var before *time.Time
	err = tx.QueryRow(ctx, `
		SELECT CASE WHEN payment_method = 'in_person' THEN paid_through END
		FROM subscriptions WHERE workspace_id = $1 FOR UPDATE`, workspaceID).Scan(&before)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return domain.PlanOrder{}, time.Time{}, fmt.Errorf("activate plan order: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE plan_orders o
		SET status_before = s.status, plan_before = s.plan, locations_before = s.locations,
		    billing_interval_before = s.billing_interval, unit_price_cents_before = s.unit_price_cents,
		    payment_method_before = s.payment_method
		FROM subscriptions s WHERE o.id = $1 AND s.workspace_id = o.workspace_id`, orderID); err != nil {
		return domain.PlanOrder{}, time.Time{}, fmt.Errorf("activate plan order: %w", err)
	}

	var months, weeks int
	err = tx.QueryRow(ctx, `
		UPDATE plan_orders
		SET status = 'activated',
		    -- A launch offer order always covers its fixed months.
		    months_paid = CASE WHEN launch_offer THEN $5::int WHEN billing_interval = 'month' THEN $2::int END,
		    weeks_paid = CASE WHEN billing_interval = 'week' THEN $2::int END,
		    activated_at = NOW(), activated_by_email = $3
		WHERE id = $1 AND status = 'pending' AND billing_interval = $4
		RETURNING COALESCE(months_paid, 0), COALESCE(weeks_paid, 0)`, orderID, periods, by, interval, domain.LaunchOfferMonths).Scan(&months, &weeks)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PlanOrder{}, time.Time{}, ErrNotFound
	}
	if err != nil {
		return domain.PlanOrder{}, time.Time{}, fmt.Errorf("activate plan order: %w", err)
	}

	var paidThrough time.Time
	err = tx.QueryRow(ctx, `
		INSERT INTO subscriptions (workspace_id, status, plan, locations, payment_method, paid_through, billing_interval, unit_price_cents)
		SELECT o.workspace_id, 'active', o.plan, o.locations, 'in_person',
		       `+paidThroughFrom("$4::date")+`,
		       o.billing_interval, o.unit_price_cents
		FROM plan_orders o WHERE o.id = $1
		ON CONFLICT (workspace_id) DO UPDATE
		SET status = 'active', plan = EXCLUDED.plan, locations = EXCLUDED.locations,
		    payment_method = 'in_person', billing_interval = EXCLUDED.billing_interval,
		    unit_price_cents = EXCLUDED.unit_price_cents,
		    -- Renewals add on to the days already paid for.
		    paid_through = `+paidThroughFrom(`GREATEST(
		        CASE WHEN subscriptions.payment_method = 'in_person' THEN subscriptions.paid_through + 1 END,
		        $4::date)`)+`,
		    updated_at = NOW()
		RETURNING paid_through`, orderID, months, weeks, today.Format("2006-01-02")).Scan(&paidThrough)
	if err != nil {
		return domain.PlanOrder{}, time.Time{}, fmt.Errorf("activate plan: %w", err)
	}

	o, err := scanOrder(tx.QueryRow(ctx, `
		SELECT `+orderColumns+`
		FROM plan_orders o LEFT JOIN workspaces w ON w.id = o.workspace_id
		WHERE o.id = $1`, orderID))
	if err != nil {
		return domain.PlanOrder{}, time.Time{}, fmt.Errorf("activate plan order: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO growth_conversion_events (workspace_id, event_type) SELECT workspace_id, 'in_person_plan_activated' FROM plan_orders WHERE id = $1 AND status = 'activated' AND unit_price_cents > 0 AND (COALESCE(months_paid, 0) > 0 OR COALESCE(weeks_paid, 0) > 0) ON CONFLICT DO NOTHING`, orderID); err != nil {
		return domain.PlanOrder{}, time.Time{}, fmt.Errorf("record plan activation: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE plan_orders
		SET periods_due = COALESCE(weeks_paid, months_paid), paid_through_before = $2, paid_through_after = $3
		WHERE id = $1`, orderID, before, paidThrough); err != nil {
		return domain.PlanOrder{}, time.Time{}, fmt.Errorf("activate plan order: %w", err)
	}
	o.PeriodsDue = o.PeriodsPaid
	return o, paidThrough, nil
}

func (r *subscriptionRepository) ActivateOrder(ctx context.Context, orderID, periods int, interval domain.BillingInterval, by string, today time.Time) (domain.PlanOrder, time.Time, error) {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.PlanOrder{}, time.Time{}, fmt.Errorf("activate plan order: %w", err)
	}
	defer tx.Rollback(ctx)

	o, paidThrough, err := activateOrderTx(ctx, tx, orderID, periods, interval, by, today)
	if err != nil {
		return domain.PlanOrder{}, time.Time{}, err
	}
	// Record what was collected in the payment ledger (#938), so the order
	// can be refunded later. Earlier partial payments count toward it.
	if _, err := recordBalancePaid(ctx, tx, o, by); err != nil {
		return domain.PlanOrder{}, time.Time{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.PlanOrder{}, time.Time{}, fmt.Errorf("activate plan order: %w", err)
	}
	return o, paidThrough, nil
}
