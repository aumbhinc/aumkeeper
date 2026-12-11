package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

func (r *adminRepository) Users(ctx context.Context, now time.Time, search string, limit, offset int) ([]domain.AdminUser, error) {
	// strpos, not LIKE, so % and _ in the search are ordinary characters.
	rows, err := r.repos.DB.Query(ctx, `
		SELECT u.email, u.full_name, u.email_verified_at IS NOT NULL, u.created_at,
		       COALESCE(w.name, ''), COALESCE(m.role, ''),
		       COALESCE(`+effectiveStatus("s", "$1::timestamptz")+`, 'canceled'), s.trial_ends_at
		FROM users u
		LEFT JOIN workspace_members m ON m.user_id = u.id
		LEFT JOIN workspaces w ON w.id = m.workspace_id
		LEFT JOIN subscriptions s ON s.workspace_id = w.id
		WHERE $2 = '' OR strpos(lower(u.email), lower($2)) > 0
		   OR strpos(lower(u.full_name), lower($2)) > 0
		   OR strpos(lower(w.name), lower($2)) > 0
		ORDER BY u.created_at DESC, u.id DESC, w.id
		LIMIT $3 OFFSET $4`, now, search, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("admin users: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.AdminUser, error) {
		var u domain.AdminUser
		var trialEnds *time.Time
		err := row.Scan(&u.Email, &u.FullName, &u.Verified, &u.CreatedAt,
			&u.Business, &u.Role, &u.Sub.Status, &trialEnds)
		if trialEnds != nil {
			u.Sub.TrialEndsAt = *trialEnds
		}
		return u, err
	})
}
