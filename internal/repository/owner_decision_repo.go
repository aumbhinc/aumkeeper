package repository

import (
	"context"
	"time"

	"aumkeeper/internal/domain"
)

// OwnerDecisionRepository stores recommendations and their terminal decisions.
type OwnerDecisionRepository struct {
	repos *Repositories
}

func NewOwnerDecisionRepository(r *Repositories) *OwnerDecisionRepository {
	return &OwnerDecisionRepository{repos: r}
}

// Create is for trusted server-side recommendation generation only.
func (r *OwnerDecisionRepository) Create(ctx context.Context, d domain.OwnerDecision) error {
	_, err := r.repos.DB.Exec(ctx, `
		INSERT INTO owner_decisions (workspace_id, id, kind, summary)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (workspace_id, id) DO NOTHING
	`, d.WorkspaceID, d.ID, d.Kind, d.Summary)
	return err
}

// Decide requires actor and workspace IDs from authenticated server context.
// Membership and decision rows are locked until the audit and state commit.
func (r *OwnerDecisionRepository) Decide(ctx context.Context, ws, actor int, id, status, reason string) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var role string
	if err := tx.QueryRow(ctx, `
		SELECT role FROM workspace_members
		WHERE workspace_id = $1 AND user_id = $2 FOR UPDATE
	`, ws, actor).Scan(&role); err != nil {
		return err
	}
	var d domain.OwnerDecision
	if err := tx.QueryRow(ctx, `
		SELECT workspace_id, id, kind, summary, status FROM owner_decisions
		WHERE workspace_id = $1 AND id = $2 FOR UPDATE
	`, ws, id).Scan(&d.WorkspaceID, &d.ID, &d.Kind, &d.Summary, &d.Status); err != nil {
		return err
	}
	next, audit, err := d.Decide(ws, actor, role == "owner", status, reason, time.Now())
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE owner_decisions SET status = $3 WHERE workspace_id = $1 AND id = $2
	`, ws, id, next.Status); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO owner_decision_audit
		(workspace_id, decision_id, actor_id, from_status, to_status, reason, decided_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`, audit.WorkspaceID, audit.DecisionID, audit.ActorID, audit.From, audit.To, audit.Reason, audit.At); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
