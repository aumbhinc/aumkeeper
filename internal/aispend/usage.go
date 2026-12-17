package aispend

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/domain"
)

// FeatureUse is one feature's share of a month's AI spending.
type FeatureUse struct {
	Feature string
	Calls   int64
	Cents   int64 // rounded up
}

// Usage is what a business has spent on AI this UTC month, for its owner
// (#905).
type Usage struct {
	SpentCents   int64 // settled and still-reserved, rounded up
	PlanCapCents int64
	// OwnerCapCents is the owner's own lower cap; nil when none is set.
	OwnerCapCents *int64
	// CapCents is the cap in force: the lower of the two.
	CapCents int64
	Features []FeatureUse
	// PlatformStopped is true while AI_SPEND_KILL is on.
	PlatformStopped bool
}

// Usage reports business ws's spending this UTC month.
func (g *Guard) Usage(ctx context.Context, ws domain.Workspace) (Usage, error) {
	tier, err := g.Tier(ctx, ws)
	if err != nil {
		return Usage{}, err
	}
	u := Usage{PlanCapCents: g.Config.PlanMonthlyCents[tier], PlatformStopped: g.Config.Disabled}
	u.CapCents = u.PlanCapCents
	var owner int64
	switch err := g.Pool.QueryRow(ctx, `SELECT monthly_cap_cents FROM ai_spend_limits WHERE workspace_id = $1`, ws.ID).Scan(&owner); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return Usage{}, err
	default:
		u.OwnerCapCents = &owner
		if owner < u.CapCents {
			u.CapCents = owner
		}
	}
	rows, err := g.Pool.Query(ctx, `SELECT feature, COUNT(*), COALESCE(SUM(CASE WHEN status = 'settled' THEN cost_millicents
			WHEN status = 'reserved' AND created_at > now() - make_interval(secs => $2) THEN reserved_millicents
			ELSE 0 END), 0)
		FROM ai_spend_events
		WHERE workspace_id = $1 AND status <> 'released'
		AND created_at >= date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'
		GROUP BY feature ORDER BY 3 DESC, feature`, ws.ID, reservationTTL.Seconds())
	if err != nil {
		return Usage{}, err
	}
	defer rows.Close()
	var total int64
	for rows.Next() {
		var f FeatureUse
		var millicents int64
		if err := rows.Scan(&f.Feature, &f.Calls, &millicents); err != nil {
			return Usage{}, err
		}
		f.Cents = ceilDiv(millicents, 1000)
		total += millicents
		u.Features = append(u.Features, f)
	}
	u.SpentCents = ceilDiv(total, 1000)
	return u, rows.Err()
}

// ErrNotManager refuses a cap change by someone who is not an owner or
// admin of the business.
var ErrNotManager = errors.New("aispend: only an owner or admin can set the AI cap")

// SetOwnerCap sets business ws's own monthly cap in cents, or clears it
// when cents is nil. It can be set above the plan's cap, but the plan's
// still applies: the lower one is in force. userID must be an owner or
// admin of the business, checked in the same statement.
func (g *Guard) SetOwnerCap(ctx context.Context, ws, userID int, cents *int64) error {
	if cents != nil && *cents < 0 {
		return errors.New("aispend: a cap cannot be negative")
	}
	const manager = `EXISTS (SELECT 1 FROM workspace_members WHERE workspace_id = $1::bigint AND user_id = $2::bigint AND role IN ('owner', 'admin'))`
	if cents == nil {
		var ok bool
		if err := g.Pool.QueryRow(ctx, `SELECT `+manager, ws, userID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrNotManager
		}
		_, err := g.Pool.Exec(ctx, `DELETE FROM ai_spend_limits WHERE workspace_id = $1`, ws)
		return err
	}
	tag, err := g.Pool.Exec(ctx, `INSERT INTO ai_spend_limits (workspace_id, monthly_cap_cents, updated_by)
		SELECT $1::bigint, $3::bigint, $2::bigint WHERE `+manager+`
		ON CONFLICT (workspace_id) DO UPDATE SET monthly_cap_cents = EXCLUDED.monthly_cap_cents,
			updated_by = EXCLUDED.updated_by, updated_at = now()`, ws, userID, *cents)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotManager
	}
	return nil
}
