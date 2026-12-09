package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// MyDayRepository finds the staff record behind a team member's login.
type MyDayRepository interface {
	// StaffForUser returns the active staff record linked to userID in the
	// workspace. When none is linked yet, it links the unlinked staff record
	// whose email matches (case-insensitive) and returns it. ErrNotFound
	// when there is no match.
	StaffForUser(ctx context.Context, workspaceID, userID int, email string) (id int, name, role string, err error)
}

type myDayRepository struct{ repos *Repositories }

func NewMyDayRepository(r *Repositories) MyDayRepository { return &myDayRepository{repos: r} }

func (r *myDayRepository) StaffForUser(ctx context.Context, workspaceID, userID int, email string) (int, string, string, error) {
	var id int
	var name, role string
	scan := func(row pgx.Row) error { return row.Scan(&id, &name, &role) }
	err := scan(r.repos.DB.QueryRow(ctx, `
		SELECT id, trim(first_name || ' ' || last_name), job_role FROM staff
		WHERE workspace_id = $1 AND user_id = $2`, workspaceID, userID))
	if err == nil {
		return id, name, role, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, "", "", fmt.Errorf("staff for user: %w", err)
	}
	if email == "" {
		return 0, "", "", ErrNotFound
	}
	err = scan(r.repos.DB.QueryRow(ctx, `
		UPDATE staff SET user_id = $2, updated_at = NOW()
		WHERE id = (SELECT id FROM staff
		            WHERE workspace_id = $1 AND user_id IS NULL AND lower(email) = lower($3) AND status = 'active'
		            ORDER BY id LIMIT 1)
		RETURNING id, trim(first_name || ' ' || last_name), job_role`, workspaceID, userID, email))
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", "", ErrNotFound
	}
	if err != nil {
		return 0, "", "", fmt.Errorf("link staff to user: %w", err)
	}
	return id, name, role, nil
}
