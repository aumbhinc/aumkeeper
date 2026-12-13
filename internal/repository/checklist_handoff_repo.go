package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/domain"
)

func (r *checklistRepository) Handoff(ctx context.Context, workspaceID, itemID int, day time.Time, note string, userID int, name string) (bool, error) {
	// The step must be active in this workspace and not yet ticked for day.
	var checklistName, title string
	var ticked bool
	err := r.repos.DB.QueryRow(ctx, `
		SELECT c.name, i.title,
		       EXISTS (SELECT 1 FROM checklist_ticks t WHERE t.item_id = i.id AND t.day = $3::date)
		FROM checklist_items i JOIN checklists c ON c.id = i.checklist_id
		WHERE i.id = $2 AND c.workspace_id = $1 AND NOT i.archived AND NOT c.archived`,
		workspaceID, itemID, dayString(day)).Scan(&checklistName, &title, &ticked)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("find checklist step: %w", err)
	}
	if ticked {
		return false, ErrAlreadyDone
	}
	var by *int
	if userID > 0 {
		by = &userID
	}
	// The unique index allows one open handoff per step; a retry is a no-op.
	tag, err := r.repos.DB.Exec(ctx, `
		INSERT INTO checklist_handoffs (workspace_id, item_id, day, checklist_name, item_title, note, created_by, created_by_name)
		VALUES ($1, $2, $3::date, $4, $5, $6, $7, $8)
		ON CONFLICT DO NOTHING`,
		workspaceID, itemID, dayString(day), checklistName, title, note, by, name)
	if err != nil {
		return false, fmt.Errorf("hand off checklist step: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (r *checklistRepository) OpenHandoffs(ctx context.Context, workspaceID int) ([]domain.Handoff, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, checklist_name, item_title, note, created_by_name, created_at
		FROM checklist_handoffs
		WHERE workspace_id = $1 AND resolved_at IS NULL
		ORDER BY created_at, id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list handoffs: %w", err)
	}
	defer rows.Close()
	var out []domain.Handoff
	for rows.Next() {
		var h domain.Handoff
		if err := rows.Scan(&h.ID, &h.ChecklistName, &h.ItemTitle, &h.Note, &h.ByName, &h.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan handoff: %w", err)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (r *checklistRepository) ResolveHandoff(ctx context.Context, workspaceID, id int, userID int, name string) error {
	var by *int
	if userID > 0 {
		by = &userID
	}
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE checklist_handoffs
		SET resolved_at = NOW(), resolved_by = $3, resolved_by_name = $4
		WHERE workspace_id = $1 AND id = $2 AND resolved_at IS NULL`,
		workspaceID, id, by, name)
	if err != nil {
		return fmt.Errorf("resolve handoff: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
