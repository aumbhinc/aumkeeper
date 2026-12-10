package repository

import (
	"context"
	"fmt"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// launchOfferLock is the advisory lock that serializes launch offer claims.
const launchOfferLock = 727052

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// launchOffer counts claimed spots (open and paid orders; a cancelled one
// frees its spot) and checks that the workspace never had a paid plan and
// has not claimed the offer already.
func launchOffer(ctx context.Context, q queryRower, workspaceID int) (domain.LaunchOffer, error) {
	var claimed int
	var eligible bool
	err := q.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM plan_orders WHERE launch_offer AND status <> 'cancelled'),
		       NOT EXISTS (SELECT 1 FROM plan_orders WHERE workspace_id = $1
		                   AND (status = 'activated' OR (launch_offer AND status <> 'cancelled')))
		       AND NOT EXISTS (SELECT 1 FROM subscriptions WHERE workspace_id = $1
		                       AND (status <> 'trialing' OR COALESCE(stripe_subscription_id, '') <> ''))`,
		workspaceID).Scan(&claimed, &eligible)
	if err != nil {
		return domain.LaunchOffer{}, fmt.Errorf("launch offer: %w", err)
	}
	left := max(0, domain.LaunchOfferSpots-claimed)
	return domain.LaunchOffer{SpotsLeft: left, Eligible: eligible && left > 0}, nil
}

func (r *subscriptionRepository) LaunchOffer(ctx context.Context, workspaceID int) (domain.LaunchOffer, error) {
	return launchOffer(ctx, r.repos.DB, workspaceID)
}
