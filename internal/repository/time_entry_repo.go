package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// ErrAlreadyClockedIn is returned when the staff member has an open shift.
	ErrAlreadyClockedIn = errors.New("already clocked in")
	// ErrNotClockedIn is returned on clock-out when there is no open shift.
	ErrNotClockedIn = errors.New("not clocked in")
	// ErrNotFound is returned when a referenced record does not exist.
	ErrNotFound = errors.New("not found")
)

// TimeEntryRepository methods only see staff in the given workspace: a
// staff ID from another workspace behaves like one that does not exist.
type TimeEntryRepository interface {
	// ClockIn opens a shift for staffID starting at `at`. Only active staff
	// can start a shift; anyone else behaves like an unknown ID.
	ClockIn(ctx context.Context, workspaceID, staffID int, at time.Time) (domain.TimeEntry, error)
	// ClockOut closes staffID's open shift at `at`.
	ClockOut(ctx context.Context, workspaceID, staffID int, at time.Time) (domain.TimeEntry, error)
	// OpenShifts returns the workspace's open shifts, keyed by staff ID.
	OpenShifts(ctx context.Context, workspaceID int) (map[int]domain.TimeEntry, error)
	// Recent returns the latest shifts (newest clock-in first) with staff names.
	Recent(ctx context.Context, workspaceID, limit int) ([]domain.TimeEntry, error)
	// Overlapping returns the workspace's shifts that overlap [from, to) —
	// including open shifts that started before `to` — with staff names,
	// oldest first.
	Overlapping(ctx context.Context, workspaceID int, from, to time.Time) ([]domain.TimeEntry, error)
}

type timeEntryRepository struct {
	repos *Repositories
}

func NewTimeEntryRepository(r *Repositories) TimeEntryRepository {
	return &timeEntryRepository{repos: r}
}

func (r *timeEntryRepository) ClockIn(ctx context.Context, workspaceID, staffID int, at time.Time) (domain.TimeEntry, error) {
	e := domain.TimeEntry{StaffID: staffID}
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO time_entries (staff_id, clock_in)
		SELECT id, $2 FROM staff
		WHERE id = $1 AND workspace_id = $3
		  AND COALESCE(NULLIF(status, ''), 'active') = 'active'
		RETURNING id, clock_in
	`, staffID, at, workspaceID).Scan(&e.ID, &e.ClockIn)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.TimeEntry{}, ErrNotFound
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch pgErr.Code {
			case "23505": // unique_violation: idx_time_entries_one_open
				return domain.TimeEntry{}, ErrAlreadyClockedIn
			case "23503": // foreign_key_violation: unknown staff
				return domain.TimeEntry{}, ErrNotFound
			}
		}
		return domain.TimeEntry{}, fmt.Errorf("clock in: %w", err)
	}
	return e, nil
}

func (r *timeEntryRepository) ClockOut(ctx context.Context, workspaceID, staffID int, at time.Time) (domain.TimeEntry, error) {
	e := domain.TimeEntry{StaffID: staffID}
	var out time.Time
	err := r.repos.DB.QueryRow(ctx, `
		UPDATE time_entries
		SET clock_out = GREATEST($2, clock_in), version = version + 1, updated_at = NOW()
		WHERE staff_id = $1 AND clock_out IS NULL
		  AND staff_id IN (SELECT id FROM staff WHERE workspace_id = $3)
		RETURNING id, clock_in, clock_out
	`, staffID, at, workspaceID).Scan(&e.ID, &e.ClockIn, &out)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.TimeEntry{}, ErrNotClockedIn
	}
	if err != nil {
		return domain.TimeEntry{}, fmt.Errorf("clock out: %w", err)
	}
	e.ClockOut = &out
	return e, nil
}

func (r *timeEntryRepository) OpenShifts(ctx context.Context, workspaceID int) (map[int]domain.TimeEntry, error) {
	return readOpenShifts(ctx, r.repos.DB, workspaceID)
}

func readOpenShifts(ctx context.Context, db db, workspaceID int) (map[int]domain.TimeEntry, error) {
	rows, err := db.Query(ctx, `
		SELECT t.id, t.staff_id, t.clock_in
		FROM time_entries t
		JOIN staff s ON s.id = t.staff_id
		WHERE t.clock_out IS NULL AND s.workspace_id = $1
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("open shifts: %w", err)
	}
	defer rows.Close()

	out := map[int]domain.TimeEntry{}
	for rows.Next() {
		var e domain.TimeEntry
		if err := rows.Scan(&e.ID, &e.StaffID, &e.ClockIn); err != nil {
			return nil, fmt.Errorf("scan open shift: %w", err)
		}
		out[e.StaffID] = e
	}
	return out, rows.Err()
}

func (r *timeEntryRepository) Overlapping(ctx context.Context, workspaceID int, from, to time.Time) ([]domain.TimeEntry, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT t.id, t.staff_id,
		       concat_ws(' ', s.first_name, NULLIF(s.middle_name, ''), NULLIF(s.last_name, '')),
		       t.clock_in, t.clock_out, t.version, t.reviewed_at IS NOT NULL
		FROM time_entries t
		JOIN staff s ON s.id = t.staff_id
		WHERE s.workspace_id = $3
		  AND t.clock_in < $2
		  AND (t.clock_out IS NULL OR t.clock_out > $1)
		ORDER BY t.clock_in, t.id
	`, from, to, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("shifts between: %w", err)
	}
	return scanNamedEntries(rows)
}

func (r *timeEntryRepository) Recent(ctx context.Context, workspaceID, limit int) ([]domain.TimeEntry, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT t.id, t.staff_id,
		       concat_ws(' ', s.first_name, NULLIF(s.middle_name, ''), NULLIF(s.last_name, '')),
		       t.clock_in, t.clock_out, t.version, t.reviewed_at IS NOT NULL
		FROM time_entries t
		JOIN staff s ON s.id = t.staff_id
		WHERE s.workspace_id = $1
		ORDER BY t.clock_in DESC, t.id DESC
		LIMIT $2
	`, workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("recent shifts: %w", err)
	}
	return scanNamedEntries(rows)
}

// scanNamedEntries reads rows of (id, staff_id, staff name, clock_in,
// clock_out, version, reviewed).
func scanNamedEntries(rows pgx.Rows) ([]domain.TimeEntry, error) {
	defer rows.Close()

	var out []domain.TimeEntry
	for rows.Next() {
		var e domain.TimeEntry
		if err := rows.Scan(&e.ID, &e.StaffID, &e.StaffName, &e.ClockIn, &e.ClockOut, &e.Version, &e.Reviewed); err != nil {
			return nil, fmt.Errorf("scan shift: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
