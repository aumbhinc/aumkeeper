package repository

import (
	"context"
	"errors"
	"strings"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrNotDraftAnymore: the item was already put online, or otherwise
	// left draft, so the review form has nothing left to do.
	ErrNotDraftAnymore = errors.New("this item is no longer a draft")
	// ErrReviewOutdated: the item or the store changed after the review
	// page was opened.
	ErrReviewOutdated = errors.New("the item or store changed since it was reviewed")
)

// GoOnlineReviewVersion identifies what the owner is looking at on the
// review page: the draft item and the store, including whether it is live.
// pgx.ErrNoRows if the workspace has no such product.
func GoOnlineReviewVersion(ctx context.Context, db StorefrontQueryer, workspaceID, productID int) (string, error) {
	var v string
	err := db.QueryRow(ctx, `
		SELECT (EXTRACT(EPOCH FROM p.updated_at) * 1000000)::bigint::text || '.' || COALESCE((
			SELECT (EXTRACT(EPOCH FROM s.updated_at) * 1000000)::bigint::text || '.' || s.enabled::text
			FROM storefronts s WHERE s.workspace_id = p.workspace_id), 'new')
		FROM products p WHERE p.workspace_id = $1 AND p.id = $2
	`, workspaceID, productID).Scan(&v)
	return v, err
}

// ReviewedStoreClosed reports whether a GoOnlineReviewVersion was read while
// the store existed and was switched off, so going online would open it.
func ReviewedStoreClosed(version string) bool {
	return strings.HasSuffix(version, ".false")
}

// ReviewedItem is the owner's approved review form.
type ReviewedItem struct {
	// Product is the draft with the reviewed details applied, as active.
	Product domain.Product
	// ReadAt is the UpdatedAt of the draft the details were applied to.
	ReadAt time.Time
	// Version is GoOnlineReviewVersion when the review page was opened.
	Version string
	// Mode is how customers buy it (SellOrder, SellQuote or SellShow); ""
	// is SellQuote, what this step did before owners could choose (#1499).
	Mode string
	// Changes are the product history lines.
	Changes []string
}

// PublishReviewedItem puts the reviewed draft online in one transaction:
// it activates the product, publishes it the way the owner chose to sell it
// (#1499), creates the store if there is none and switches it on.
// Either all of that happens or none of it. It writes only while the item
// is still a draft and nothing has changed since the review page was
// opened, so a repeated or old form can't undo a newer decision. It
// requires prior owner authorization.
func PublishReviewedItem(ctx context.Context, db txBeginner, workspaceID int, item ReviewedItem, by domain.User) error {
	p := item.Product
	if workspaceID <= 0 || p.WorkspaceID != workspaceID || p.ID <= 0 {
		return errors.New("invalid storefront workspace")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// Same lock order as GoOnline: workspace, store, product. NO KEY leaves
	// other writers free to add rows that reference the workspace.
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM workspaces WHERE id=$1 FOR NO KEY UPDATE`, workspaceID).Scan(&name); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM storefronts WHERE workspace_id=$1 FOR UPDATE`, workspaceID); err != nil {
		return err
	}
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM products WHERE workspace_id=$1 AND id=$2 FOR UPDATE`, workspaceID, p.ID).Scan(&status); errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if status != domain.ProductStatusDraft {
		return ErrNotDraftAnymore
	}
	version, err := GoOnlineReviewVersion(ctx, tx, workspaceID, p.ID)
	if err != nil {
		return err
	}
	if version != item.Version {
		return ErrReviewOutdated
	}
	if _, err := updateProductTx(ctx, tx, p, item.ReadAt, by, item.Changes); errors.Is(err, ErrEditConflict) {
		return ErrReviewOutdated
	} else if err != nil {
		return err
	}
	mode := item.Mode
	if mode == "" {
		mode = SellQuote
	}
	pub, known := OnlinePublishing{Published: true, PriceCents: domain.Cents(p.Price)}.WithMode(mode)
	if !known || (mode != SellQuote && pub.PriceCents <= 0) {
		return errors.New("invalid selling mode")
	}
	if err := SaveOnlinePublishing(ctx, tx, workspaceID, p.ID, pub); err != nil {
		return err
	}
	if _, _, err := ensureStorefront(ctx, tx, workspaceID, name); err != nil {
		return err
	}
	if err := SetStorefrontLive(ctx, tx, workspaceID, true); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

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
			-- GREATEST ignores NULL, so an unknown time would become 0.
			SELECT CASE WHEN max(t.used_at) IS NOT NULL
				THEN GREATEST(0, EXTRACT(EPOCH FROM now() - max(t.used_at)))::int END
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
	// going online, over the Timed businesses.
	MedianSecondsOnline int
	// Timed is how many of WentOnline have a known duration.
	Timed int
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
			(SELECT count(e.seconds_from_signin) FROM growth_conversion_events e JOIN cohort USING (workspace_id)
				WHERE e.event_type = 'went_online')::int,
			(SELECT count(*) FROM growth_conversion_events e JOIN cohort USING (workspace_id)
				WHERE e.event_type = 'went_online' AND e.seconds_from_signin <= 60)::int
	`, days).Scan(&f.Created, &f.PhotoTaken, &f.WentOnline, &f.MedianSecondsOnline, &f.Timed, &f.WithinTarget)
	return f, err
}
