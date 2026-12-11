package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// ShiftRepository stores scheduled shifts.
type ShiftRepository interface {
	// List returns shifts starting in [from, to), with staff names, oldest
	// first. staffID 0 means everyone; publishedOnly hides drafts.
	List(ctx context.Context, workspaceID, staffID int, from, to time.Time, publishedOnly bool) ([]domain.Shift, error)
	Get(ctx context.Context, workspaceID, id int) (domain.Shift, error)
	// Create adds a shift for a staff member of the workspace (ErrNotFound
	// if the staff member is not theirs).
	Create(ctx context.Context, s domain.Shift, userID int) (int, error)
	// Update changes a shift's staff, times, position and notes. A changed
	// shift goes back to draft so staff see it only once republished.
	Update(ctx context.Context, s domain.Shift) error
	Delete(ctx context.Context, workspaceID, id int) error
	// Publish marks every draft starting in [from, to) as published and
	// says how many.
	Publish(ctx context.Context, workspaceID int, from, to time.Time) (int, error)
}

type shiftRepository struct{ repos *Repositories }

func NewShiftRepository(repos *Repositories) ShiftRepository { return &shiftRepository{repos: repos} }

const shiftColumns = `s.id, s.workspace_id, s.staff_id, trim(st.first_name || ' ' || st.last_name),
	s.starts_at, s.ends_at, s.position, s.notes, s.published_at IS NOT NULL`

func scanShift(row pgx.Row) (domain.Shift, error) {
	var s domain.Shift
	err := row.Scan(&s.ID, &s.WorkspaceID, &s.StaffID, &s.StaffName, &s.Start, &s.End, &s.Position, &s.Notes, &s.Published)
	return s, err
}

func (r *shiftRepository) List(ctx context.Context, workspaceID, staffID int, from, to time.Time, publishedOnly bool) ([]domain.Shift, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT `+shiftColumns+`
		FROM shifts s JOIN staff st ON st.id = s.staff_id
		WHERE s.workspace_id = $1 AND ($2 = 0 OR s.staff_id = $2)
		  AND s.starts_at >= $3 AND s.starts_at < $4
		  AND (NOT $5 OR s.published_at IS NOT NULL)
		ORDER BY s.starts_at, lower(st.first_name), s.id`, workspaceID, staffID, from, to, publishedOnly)
	if err != nil {
		return nil, fmt.Errorf("list shifts: %w", err)
	}
	defer rows.Close()
	var out []domain.Shift
	for rows.Next() {
		s, err := scanShift(rows)
		if err != nil {
			return nil, fmt.Errorf("scan shift: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *shiftRepository) Get(ctx context.Context, workspaceID, id int) (domain.Shift, error) {
	s, err := scanShift(r.repos.DB.QueryRow(ctx, `
		SELECT `+shiftColumns+` FROM shifts s JOIN staff st ON st.id = s.staff_id
		WHERE s.workspace_id = $1 AND s.id = $2`, workspaceID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNotFound
	}
	if err != nil {
		return s, fmt.Errorf("get shift: %w", err)
	}
	return s, nil
}

func (r *shiftRepository) Create(ctx context.Context, s domain.Shift, userID int) (int, error) {
	var id int
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at, position, notes, created_by)
		SELECT $1, st.id, $3, $4, $5, $6, $7 FROM staff st WHERE st.workspace_id = $1 AND st.id = $2
		RETURNING id`, s.WorkspaceID, s.StaffID, s.Start, s.End, s.Position, s.Notes, nullIfZero(userID)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("create shift: %w", err)
	}
	return id, nil
}

func (r *shiftRepository) Update(ctx context.Context, s domain.Shift) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE shifts SET staff_id = st.id, starts_at = $4, ends_at = $5, position = $6, notes = $7,
		       published_at = NULL, updated_at = NOW()
		FROM staff st
		WHERE shifts.workspace_id = $1 AND shifts.id = $2 AND st.workspace_id = $1 AND st.id = $3`,
		s.WorkspaceID, s.ID, s.StaffID, s.Start, s.End, s.Position, s.Notes)
	if err != nil {
		return fmt.Errorf("update shift: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *shiftRepository) Delete(ctx context.Context, workspaceID, id int) error {
	tag, err := r.repos.DB.Exec(ctx, `DELETE FROM shifts WHERE workspace_id = $1 AND id = $2`, workspaceID, id)
	if err != nil {
		return fmt.Errorf("delete shift: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *shiftRepository) Publish(ctx context.Context, workspaceID int, from, to time.Time) (int, error) {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE shifts SET published_at = NOW()
		WHERE workspace_id = $1 AND starts_at >= $2 AND starts_at < $3 AND published_at IS NULL`, workspaceID, from, to)
	if err != nil {
		return 0, fmt.Errorf("publish shifts: %w", err)
	}
	return int(tag.RowsAffected()), nil
}
