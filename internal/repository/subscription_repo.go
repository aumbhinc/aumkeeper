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
	// ApplyStripe sets the plan for the workspace whose Stripe customer is
	// customerID, and returns that workspace's ID. The plan becomes a card
	// plan. It returns ErrNotFound if no workspace has that customer, or if
	// a subscription other than the workspace's current one was canceled
	// (an old one).
	ApplyStripe(ctx context.Context, customerID, subscriptionID, status, plan string, locations int, rate domain.BillingRate) (int, error)

	// CreateOrder saves an order for a plan paid in person. It returns
	// ErrOrderPending if the workspace already has an open order.
	CreateOrder(ctx context.Context, o domain.PlanOrder) (domain.PlanOrder, error)
	// PendingOrder returns the workspace's open order (ErrNotFound if none).
	PendingOrder(ctx context.Context, workspaceID int) (domain.PlanOrder, error)
	// CancelOrder cancels the workspace's open order (ErrNotFound if none).
	CancelOrder(ctx context.Context, workspaceID, orderID int) error
	// Orders lists orders from every workspace, newest first, with the
	// workspace's name: open ones only when pendingOnly.
	Orders(ctx context.Context, pendingOnly bool, limit int) ([]domain.PlanOrder, error)
	// ActivateOrder marks an open order paid for the given periods and puts its
	// workspace on that plan through the end of the purchased periods
	// (counted on from the current paid-through day, if later than
	// today). It returns ErrNotFound if the order is not open.
	ActivateOrder(ctx context.Context, orderID, periods int, interval domain.BillingInterval, by string, today time.Time) (domain.PlanOrder, time.Time, error)
	// RecordEvent stores a Stripe event ID. It returns false if the event
	// was already recorded, so it is applied once.
	RecordEvent(ctx context.Context, id, eventType string) (bool, error)
	// ForgetEvent removes a recorded event, so a Stripe retry is applied
	// after processing it failed.
	ForgetEvent(ctx context.Context, id string) error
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

func (r *subscriptionRepository) ApplyStripe(ctx context.Context, customerID, subscriptionID, status, plan string, locations int, rate domain.BillingRate) (int, error) {
	if locations < 1 {
		locations = 1
	}
	var ws int
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `
		UPDATE subscriptions
		SET status = $2, plan = $3, stripe_subscription_id = $4, locations = $5,
		    billing_interval = $6, unit_price_cents = $7,
		    payment_method = 'card', paid_through = NULL, updated_at = NOW()
		WHERE stripe_customer_id = $1
		  -- An old subscription ending must not cancel a newer one.
		  AND (stripe_subscription_id IS NULL OR stripe_subscription_id = $4 OR $2 <> 'canceled')
		  -- Honor in-person terms until they end and a new card subscription starts.
		  AND (payment_method <> 'in_person' OR
		       ($2 <> 'canceled' AND stripe_subscription_id IS DISTINCT FROM $4 AND
		        `+effectiveStatus("subscriptions", "NOW()")+` = 'canceled'))
		RETURNING workspace_id`,
		customerID, status, plan, subscriptionID, locations, rate.Interval, rate.UnitCents).Scan(&ws)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("apply stripe status: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return ws, nil
}

func (r *subscriptionRepository) RecordEvent(ctx context.Context, id, eventType string) (bool, error) {
	tag, err := r.repos.DB.Exec(ctx,
		`INSERT INTO stripe_events (id, type) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING`, id, eventType)
	if err != nil {
		return false, fmt.Errorf("record stripe event: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (r *subscriptionRepository) ForgetEvent(ctx context.Context, id string) error {
	_, err := r.repos.DB.Exec(ctx, `DELETE FROM stripe_events WHERE id = $1`, id)
	return err
}

const orderColumns = `o.id, o.workspace_id, COALESCE(w.name, ''), o.plan, o.locations,
	o.contact_name, o.contact_phone, o.notes, o.status, COALESCE(o.created_by, 0),
	o.created_by_email, o.created_at, COALESCE(o.weeks_paid, o.months_paid, 0), o.activated_at, o.activated_by_email,
	o.billing_interval, o.unit_price_cents`

func scanOrder(row interface{ Scan(...any) error }) (domain.PlanOrder, error) {
	var o domain.PlanOrder
	err := row.Scan(&o.ID, &o.WorkspaceID, &o.WorkspaceName, &o.Plan, &o.Locations,
		&o.ContactName, &o.ContactPhone, &o.Notes, &o.Status, &o.CreatedBy,
		&o.CreatedByEmail, &o.CreatedAt, &o.PeriodsPaid, &o.ActivatedAt, &o.ActivatedBy,
		&o.Rate.Interval, &o.Rate.UnitCents)
	return o, err
}

func (r *subscriptionRepository) CreateOrder(ctx context.Context, o domain.PlanOrder) (domain.PlanOrder, error) {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.PlanOrder{}, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `
		INSERT INTO plan_orders (workspace_id, plan, locations, contact_name, contact_phone, notes,
		                         created_by, created_by_email, billing_interval, unit_price_cents)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
		WHERE NOT EXISTS (SELECT 1 FROM plan_orders WHERE workspace_id = $1 AND status = 'pending')
		RETURNING id, status, created_at
	`, o.WorkspaceID, o.Plan, o.Locations, o.ContactName, o.ContactPhone, o.Notes,
		nullIfZero(o.CreatedBy), o.CreatedByEmail, o.Rate.Interval, o.Rate.UnitCents).Scan(&o.ID, &o.Status, &o.CreatedAt)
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
	tag, err := tx.Exec(ctx, `
		UPDATE plan_orders SET status = 'cancelled'
		WHERE id = $1 AND workspace_id = $2 AND status = 'pending'`, orderID, workspaceID)
	if err != nil {
		return fmt.Errorf("cancel plan order: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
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

func (r *subscriptionRepository) ActivateOrder(ctx context.Context, orderID, periods int, interval domain.BillingInterval, by string, today time.Time) (domain.PlanOrder, time.Time, error) {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.PlanOrder{}, time.Time{}, fmt.Errorf("activate plan order: %w", err)
	}
	defer tx.Rollback(ctx)

	var months, weeks int
	err = tx.QueryRow(ctx, `
		UPDATE plan_orders
		SET status = 'activated',
		    months_paid = CASE WHEN billing_interval = 'month' THEN $2::int END,
		    weeks_paid = CASE WHEN billing_interval = 'week' THEN $2::int END,
		    activated_at = NOW(), activated_by_email = $3
		WHERE id = $1 AND status = 'pending' AND billing_interval = $4
		RETURNING COALESCE(months_paid, 0), COALESCE(weeks_paid, 0)`, orderID, periods, by, interval).Scan(&months, &weeks)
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
		       ($4::date - 1 + make_interval(months => $2, weeks => $3))::date,
		       o.billing_interval, o.unit_price_cents
		FROM plan_orders o WHERE o.id = $1
		ON CONFLICT (workspace_id) DO UPDATE
		SET status = 'active', plan = EXCLUDED.plan, locations = EXCLUDED.locations,
		    payment_method = 'in_person', billing_interval = EXCLUDED.billing_interval,
		    unit_price_cents = EXCLUDED.unit_price_cents,
		    -- Renewals add on to the days already paid for.
		    paid_through = (GREATEST(
		        CASE WHEN subscriptions.payment_method = 'in_person' THEN subscriptions.paid_through END,
		        $4::date - 1) + make_interval(months => $2, weeks => $3))::date,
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
	if err := tx.Commit(ctx); err != nil {
		return domain.PlanOrder{}, time.Time{}, fmt.Errorf("activate plan order: %w", err)
	}
	return o, paidThrough, nil
}
