package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// launchOfferLock serializes a workspace's first-year claims.
const launchOfferLock = 727052

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// launchOffer checks that the workspace never had a paid plan and has no
// first-year order open or paid, and prices the start fee from when the
// workspace was created.
func launchOffer(ctx context.Context, q queryRower, workspaceID int, now time.Time) (domain.LaunchOffer, error) {
	var eligible bool
	var created time.Time
	err := q.QueryRow(ctx, `
		SELECT NOT EXISTS (SELECT 1 FROM plan_orders WHERE workspace_id = $1
		                   AND (status = 'activated' OR (launch_offer AND status <> 'cancelled')))
		       AND NOT EXISTS (SELECT 1 FROM subscriptions WHERE workspace_id = $1
		                       AND (status <> 'trialing' OR COALESCE(stripe_subscription_id, '') <> '')),
		       (SELECT created_at FROM workspaces WHERE id = $1)`,
		workspaceID).Scan(&eligible, &created)
	if err != nil {
		return domain.LaunchOffer{}, fmt.Errorf("launch offer: %w", err)
	}
	offer := domain.LaunchOffer{Eligible: eligible, FeeCents: domain.FirstYearFee(created, now)}
	if end := created.Add(domain.SignupPriceWindow); now.Before(end) {
		offer.SignupPriceEnds = end
	}
	return offer, nil
}

func (r *subscriptionRepository) LaunchOffer(ctx context.Context, workspaceID int) (domain.LaunchOffer, error) {
	return launchOffer(ctx, r.repos.DB, workspaceID, time.Now())
}
