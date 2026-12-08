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
	// customerID, and returns that workspace's ID. It returns ErrNotFound
	// if no workspace has that customer, or if a subscription other than
	// the workspace's current one was canceled (an old one).
	ApplyStripe(ctx context.Context, customerID, subscriptionID, status, plan string) (int, error)
	// RecordEvent stores a Stripe event ID. It returns false if the event
	// was already recorded, so it is applied once.
	RecordEvent(ctx context.Context, id, eventType string) (bool, error)
	// ForgetEvent removes a recorded event, so a Stripe retry is applied
	// after processing it failed.
	ForgetEvent(ctx context.Context, id string) error
}

type subscriptionRepository struct{ repos *Repositories }

func NewSubscriptionRepository(r *Repositories) SubscriptionRepository {
	return &subscriptionRepository{repos: r}
}

func (r *subscriptionRepository) Get(ctx context.Context, workspaceID int) (domain.Subscription, error) {
	var s domain.Subscription
	var trialEnds *time.Time
	err := r.repos.DB.QueryRow(ctx, `
		SELECT status, plan, trial_ends_at,
		       COALESCE(stripe_customer_id, ''), COALESCE(stripe_subscription_id, '')
		FROM subscriptions WHERE workspace_id = $1`, workspaceID,
	).Scan(&s.Status, &s.Plan, &trialEnds, &s.StripeCustomerID, &s.StripeSubscriptionID)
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
	_, err := r.repos.DB.Exec(ctx, `
		INSERT INTO subscriptions (workspace_id, status, plan, trial_ends_at, stripe_customer_id)
		SELECT id, 'trialing', 'trial', created_at + $3::interval, $2 FROM workspaces WHERE id = $1
		ON CONFLICT (workspace_id) DO UPDATE
		SET stripe_customer_id = EXCLUDED.stripe_customer_id, updated_at = NOW()`,
		workspaceID, customerID, domain.TrialLength)
	if err != nil {
		return fmt.Errorf("set stripe customer: %w", err)
	}
	return nil
}

func (r *subscriptionRepository) ApplyStripe(ctx context.Context, customerID, subscriptionID, status, plan string) (int, error) {
	var ws int
	err := r.repos.DB.QueryRow(ctx, `
		UPDATE subscriptions
		SET status = $2, plan = $3, stripe_subscription_id = $4, updated_at = NOW()
		WHERE stripe_customer_id = $1
		  -- An old subscription ending must not cancel a newer one.
		  AND (stripe_subscription_id IS NULL OR stripe_subscription_id = $4 OR $2 <> 'canceled')
		RETURNING workspace_id`,
		customerID, status, plan, subscriptionID).Scan(&ws)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("apply stripe status: %w", err)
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
