package repository

import (
	"context"
	"fmt"
	"strconv"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

func (r *Repositories) beginAudited(ctx context.Context) (pgx.Tx, error) {
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if err := bindAuditActor(ctx, tx, domain.AuditActorFrom(ctx)); err != nil {
		tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

// Bind actor metadata for this transaction only. The audit trigger and the
// change commit together, and attribution never survives pool reuse.
func bindAuditActor(ctx context.Context, tx pgx.Tx, actor domain.AuditActor) error {
	if actor.UserID == 0 && actor.Source == "" {
		return nil
	}
	id := ""
	if actor.UserID > 0 {
		id = strconv.Itoa(actor.UserID)
	}
	if _, err := tx.Exec(ctx, `
		SELECT set_config('aumkeeper.audit_actor_id', $1, true),
		       set_config('aumkeeper.audit_source', $2, true)`, id, actor.Source); err != nil {
		return fmt.Errorf("set audit actor: %w", err)
	}
	return nil
}

const AuditPageSize = 50

type AuditStore struct{ repos *Repositories }

func NewAuditStore(r *Repositories) *AuditStore { return &AuditStore{repos: r} }

func (s *AuditStore) List(ctx context.Context, workspaceID, ownerID int, before int64) ([]domain.AuditEvent, error) {
	rows, err := s.repos.DB.Query(ctx, `
		SELECT a.id, a.recorded_at, a.actor_label, a.subject, a.subject_id, a.action, a.fields
		FROM audit_events a
		JOIN workspace_members m ON m.workspace_id = a.workspace_id AND m.user_id = $2 AND m.role = 'owner'
		WHERE a.workspace_id = $1 AND ($3::bigint = 0 OR a.id < $3)
		ORDER BY a.id DESC LIMIT $4`, workspaceID, ownerID, before, AuditPageSize+1)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.AuditEvent, error) {
		var e domain.AuditEvent
		err := row.Scan(&e.ID, &e.RecordedAt, &e.Actor, &e.Subject, &e.SubjectID, &e.Action, &e.Fields)
		return e, err
	})
}
