package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
)

// trialEndSQL is domain.TrialEndFor in SQL: created + trialLength, or the
// launch special's end (launchUntil, NULL for none) if the workspace was
// created before it and it is later. GREATEST ignores NULLs.
func trialEndSQL(created, trialLength, launchUntil string) string {
	return "GREATEST(" + created + " + " + trialLength + "::interval, CASE WHEN " +
		created + " < " + launchUntil + "::timestamptz THEN " + launchUntil + "::timestamptz END)"
}

// launchFreeUntilArg is domain.LaunchFreeUntil as a query argument: nil
// when no launch special is set.
func launchFreeUntilArg() *time.Time {
	if domain.LaunchFreeUntil.IsZero() {
		return nil
	}
	t := domain.LaunchFreeUntil
	return &t
}

// ExtendTrialsForLaunch moves every free trial that ends before until out
// to until, including trials that already ended without paying, so
// existing workspaces get the launch special too. Workspaces Stripe
// manages are left alone. Running it again changes nothing, so every
// machine may run it at startup. It returns how many trials it extended.
func ExtendTrialsForLaunch(ctx context.Context, r *Repositories, until time.Time) (int64, error) {
	ctx = domain.WithAuditActor(ctx, domain.AuditActor{Source: "launch_special"})
	tx, err := r.beginAudited(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE subscriptions
		SET trial_ends_at = $1, updated_at = NOW()
		WHERE status = 'trialing'
		  AND COALESCE(stripe_subscription_id, '') = ''
		  AND (trial_ends_at IS NULL OR trial_ends_at < $1)`, until)
	if err != nil {
		return 0, fmt.Errorf("extend trials for launch: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
