package repository

import (
	"context"
	"errors"
	"fmt"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// EntitlementRepository reads the grants behind a workspace's entitlement
// (#730). Grants are written by the database when a workspace is created
// (migration 202612150700_entitlement_grants), never by a request.
type EntitlementRepository struct{ r *Repositories }

func NewEntitlementRepository(r *Repositories) *EntitlementRepository {
	return &EntitlementRepository{r: r}
}

// IntroGrant returns the workspace's complimentary month of Intelligent,
// or the zero IntroGrant if it has none.
func (e *EntitlementRepository) IntroGrant(ctx context.Context, workspaceID int) (domain.IntroGrant, error) {
	var g domain.IntroGrant
	err := e.r.DB.QueryRow(ctx, `
		SELECT starts_at, ends_at FROM entitlement_grants
		WHERE workspace_id = $1 AND kind = $2`, workspaceID, domain.IntroGrantKind).Scan(&g.StartsAt, &g.EndsAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.IntroGrant{}, nil
	}
	if err != nil {
		return domain.IntroGrant{}, fmt.Errorf("intro grant: %w", err)
	}
	return g, nil
}
