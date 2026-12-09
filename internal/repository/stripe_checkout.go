package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

var (
	ErrStripeSubscriptionOpen = errors.New("a subscription is already open")
	ErrStripeCheckoutPending  = errors.New("checkout is already open with different terms")
)

// StripeCheckoutAttempt ties concurrent requests and retries to one Stripe
// idempotency key while the original Checkout Session can still take payment.
type StripeCheckoutAttempt struct {
	ID        int64
	ExpiresAt time.Time
}

func (r *subscriptionRepository) ReserveStripeCheckout(ctx context.Context, workspaceID int, priceID string, quantity int, now time.Time) (StripeCheckoutAttempt, error) {
	var attempt StripeCheckoutAttempt
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return attempt, err
	}
	defer tx.Rollback(ctx)

	var sub domain.Subscription
	err = tx.QueryRow(ctx, `
		SELECT `+effectiveStatus("s", "NOW()")+`, payment_method, COALESCE(stripe_subscription_id, '')
		FROM subscriptions s WHERE workspace_id = $1 FOR UPDATE`, workspaceID).
		Scan(&sub.Status, &sub.PaymentMethod, &sub.StripeSubscriptionID)
	if err != nil {
		return attempt, err
	}
	if sub.CardSubscriptionOpen() || sub.Status == domain.SubActive || sub.Status == domain.SubPastDue {
		return attempt, ErrStripeSubscriptionOpen
	}

	var savedPrice string
	var savedQuantity int
	err = tx.QueryRow(ctx, `SELECT id, price_id, quantity, expires_at FROM stripe_checkout_attempts WHERE workspace_id = $1`, workspaceID).
		Scan(&attempt.ID, &savedPrice, &savedQuantity, &attempt.ExpiresAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return attempt, err
	}
	if err == nil && now.Before(attempt.ExpiresAt) {
		if savedPrice != priceID || savedQuantity != quantity {
			return attempt, ErrStripeCheckoutPending
		}
		return attempt, tx.Commit(ctx)
	}

	// Stripe requires Checkout Session expiration to be at least 30 minutes
	// after creation. An hour leaves time for provider retries and payment.
	expiresAt := now.Truncate(time.Second).Add(time.Hour)
	err = tx.QueryRow(ctx, `
		INSERT INTO stripe_checkout_attempts (workspace_id, price_id, quantity, expires_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (workspace_id) DO UPDATE
		SET id = EXCLUDED.id, price_id = EXCLUDED.price_id, quantity = EXCLUDED.quantity, expires_at = EXCLUDED.expires_at
		RETURNING id, expires_at`, workspaceID, priceID, quantity, expiresAt).
		Scan(&attempt.ID, &attempt.ExpiresAt)
	if err != nil {
		return attempt, fmt.Errorf("reserve stripe checkout: %w", err)
	}
	return attempt, tx.Commit(ctx)
}
