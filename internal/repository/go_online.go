package repository

import (
	"context"
	"errors"
)

// Steps of the zero-friction onboarding funnel (#1204), stored once per
// business in growth_conversion_events next to workspace_created.
const (
	OnboardingPhotoTaken = "first_product_photo"
	OnboardingWentOnline = "went_online"
)

// RecordOnboardingStep stores the first time a business reached step, with
// the seconds since the owner last used a sign-in link (NULL when there is
// no used link, for example a session started another way). Later repeats
// of the same step are ignored, so the first time is what is measured.
func RecordOnboardingStep(ctx context.Context, db CommerceDB, workspaceID, userID int, step string) error {
	if workspaceID <= 0 || (step != OnboardingPhotoTaken && step != OnboardingWentOnline) {
		return errors.New("invalid onboarding step")
	}
	_, err := db.Exec(ctx, `
		INSERT INTO growth_conversion_events (workspace_id, event_type, seconds_from_signin)
		VALUES ($1, $2, (
			SELECT GREATEST(0, EXTRACT(EPOCH FROM now() - max(t.used_at)))::int
			FROM login_tokens t WHERE t.user_id = $3 AND t.used_at IS NOT NULL
		))
		ON CONFLICT (workspace_id, event_type) DO NOTHING
	`, workspaceID, step, userID)
	return err
}

// OnboardingFunnel counts recently created businesses at each step and the
// median seconds from sign-in to going online, for the staff growth pages.
type OnboardingFunnel struct {
	Created, PhotoTaken, WentOnline int
	// MedianSecondsOnline is the median seconds from sign-in link to
	// going online; 0 when no business went online in the window.
	MedianSecondsOnline int
	// WithinTarget is how many went online within 60 seconds.
	WithinTarget int
}

// OnboardingFunnelSince reads the funnel for businesses created in the
// last days days.
func OnboardingFunnelSince(ctx context.Context, db StorefrontQueryer, days int) (OnboardingFunnel, error) {
	var f OnboardingFunnel
	err := db.QueryRow(ctx, `
		WITH cohort AS (
			SELECT workspace_id FROM growth_conversion_events
			WHERE event_type = 'workspace_created' AND occurred_at >= now() - make_interval(days => $1)
		)
		SELECT
			(SELECT count(*) FROM cohort)::int,
			(SELECT count(*) FROM growth_conversion_events e JOIN cohort USING (workspace_id) WHERE e.event_type = 'first_product_photo')::int,
			(SELECT count(*) FROM growth_conversion_events e JOIN cohort USING (workspace_id) WHERE e.event_type = 'went_online')::int,
			COALESCE((SELECT percentile_disc(0.5) WITHIN GROUP (ORDER BY e.seconds_from_signin)
				FROM growth_conversion_events e JOIN cohort USING (workspace_id)
				WHERE e.event_type = 'went_online' AND e.seconds_from_signin IS NOT NULL), 0)::int,
			(SELECT count(*) FROM growth_conversion_events e JOIN cohort USING (workspace_id)
				WHERE e.event_type = 'went_online' AND e.seconds_from_signin <= 60)::int
	`, days).Scan(&f.Created, &f.PhotoTaken, &f.WentOnline, &f.MedianSecondsOnline, &f.WithinTarget)
	return f, err
}
