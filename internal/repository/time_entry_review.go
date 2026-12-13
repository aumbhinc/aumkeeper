package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrShiftChanged is returned when the shift changed since the form was
	// opened, including when the same form is submitted twice.
	ErrShiftChanged = errors.New("shift changed since it was opened")
	// ErrShiftOverlap is returned when the new times overlap another shift
	// for the same person.
	ErrShiftOverlap = errors.New("shift overlaps another shift")
	// ErrShiftUnchanged is returned when a correction keeps the same times.
	ErrShiftUnchanged = errors.New("shift times are unchanged")
	// ErrShiftOpen is returned when marking a shift reviewed that is still
	// in progress.
	ErrShiftOpen = errors.New("shift is still open")
)

// ShiftDB is the database access shift review needs.
type ShiftDB interface {
	Begin(context.Context) (pgx.Tx, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// ShiftActor is the manager making a change.
type ShiftActor struct {
	UserID int
	Email  string
}

// ShiftForReview returns one of workspaceID's shifts with the staff name
// and its change history, oldest first.
func ShiftForReview(ctx context.Context, db ShiftDB, workspaceID, entryID int) (domain.TimeEntry, []domain.TimeEntryChange, error) {
	var e domain.TimeEntry
	err := db.QueryRow(ctx, `
		SELECT t.id, t.staff_id, concat_ws(' ', s.first_name, NULLIF(s.middle_name, ''), s.last_name),
		       t.clock_in, t.clock_out, t.version, t.reviewed_at IS NOT NULL
		FROM time_entries t JOIN staff s ON s.id = t.staff_id
		WHERE t.id = $1 AND s.workspace_id = $2`, entryID, workspaceID).
		Scan(&e.ID, &e.StaffID, &e.StaffName, &e.ClockIn, &e.ClockOut, &e.Version, &e.Reviewed)
	if errors.Is(err, pgx.ErrNoRows) {
		return e, nil, ErrNotFound
	}
	if err != nil {
		return e, nil, fmt.Errorf("shift: %w", err)
	}
	rows, err := db.Query(ctx, `
		SELECT kind, old_clock_in, old_clock_out, new_clock_in, new_clock_out, reason, actor_email, created_at
		FROM time_entry_changes WHERE entry_id = $1 AND workspace_id = $2 ORDER BY id`, entryID, workspaceID)
	if err != nil {
		return e, nil, fmt.Errorf("shift changes: %w", err)
	}
	defer rows.Close()
	var changes []domain.TimeEntryChange
	for rows.Next() {
		var c domain.TimeEntryChange
		if err := rows.Scan(&c.Kind, &c.OldClockIn, &c.OldClockOut, &c.NewClockIn, &c.NewClockOut, &c.Reason, &c.ActorEmail, &c.At); err != nil {
			return e, nil, fmt.Errorf("scan shift change: %w", err)
		}
		changes = append(changes, c)
	}
	return e, changes, rows.Err()
}

// lockStaff locks staffID's row so shift changes for one person run one at
// a time, and confirms the staff member belongs to workspaceID.
func lockStaff(ctx context.Context, tx pgx.Tx, workspaceID, staffID int) error {
	var id int
	err := tx.QueryRow(ctx, `SELECT id FROM staff WHERE id = $1 AND workspace_id = $2 FOR UPDATE`, staffID, workspaceID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// overlaps reports whether [in, out) overlaps another of staffID's shifts.
// A nil out means the shift is still open. exceptID is the shift being
// corrected (0 when adding).
func overlaps(ctx context.Context, tx pgx.Tx, staffID, exceptID int, in time.Time, out *time.Time) (bool, error) {
	var found bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM time_entries
			WHERE staff_id = $1 AND id <> $2
			  AND ($4::timestamptz IS NULL OR clock_in < $4)
			  AND (clock_out IS NULL OR clock_out > $3))`, staffID, exceptID, in, out).Scan(&found)
	return found, err
}

// CorrectShift changes one of workspaceID's shifts to [in, out) and marks
// it reviewed, recording the old and new times, the reason and the actor.
// version must be the shift's current version: a stale or repeated form
// gets ErrShiftChanged and changes nothing. The caller validates the times.
func CorrectShift(ctx context.Context, db ShiftDB, workspaceID, entryID, version int, in time.Time, out *time.Time, reason string, by ShiftActor) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var staffID int
	err = tx.QueryRow(ctx, `
		SELECT t.staff_id FROM time_entries t JOIN staff s ON s.id = t.staff_id
		WHERE t.id = $1 AND s.workspace_id = $2`, entryID, workspaceID).Scan(&staffID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("find shift: %w", err)
	}
	if err := lockStaff(ctx, tx, workspaceID, staffID); err != nil {
		return err
	}
	var oldIn time.Time
	var oldOut *time.Time
	var current int
	if err := tx.QueryRow(ctx, `SELECT clock_in, clock_out, version FROM time_entries WHERE id = $1 FOR UPDATE`, entryID).
		Scan(&oldIn, &oldOut, &current); err != nil {
		return fmt.Errorf("lock shift: %w", err)
	}
	if current != version {
		return ErrShiftChanged
	}
	if out == nil && oldOut != nil {
		return ErrShiftChanged // a finished shift can't be reopened
	}
	if oldIn.Equal(in) && ((oldOut == nil && out == nil) || (oldOut != nil && out != nil && oldOut.Equal(*out))) {
		return ErrShiftUnchanged
	}
	if found, err := overlaps(ctx, tx, staffID, entryID, in, out); err != nil {
		return fmt.Errorf("check overlap: %w", err)
	} else if found {
		return ErrShiftOverlap
	}
	if _, err := tx.Exec(ctx, `
		UPDATE time_entries SET clock_in = $2, clock_out = $3, version = version + 1,
		       reviewed_at = CASE WHEN $3::timestamptz IS NULL THEN NULL ELSE NOW() END,
		       reviewed_by = CASE WHEN $3::timestamptz IS NULL THEN NULL ELSE $4::bigint END,
		       updated_at = NOW()
		WHERE id = $1`, entryID, in, out, nullID(by.UserID)); err != nil {
		return fmt.Errorf("correct shift: %w", err)
	}
	if err := recordChange(ctx, tx, workspaceID, entryID, domain.ShiftCorrected, &oldIn, oldOut, in, out, reason, by); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AddMissedShift records a shift the employee forgot to punch, already
// reviewed, and returns its ID. A shift that overlaps one of the person's
// shifts, including the same shift submitted twice, gets ErrShiftOverlap.
func AddMissedShift(ctx context.Context, db ShiftDB, workspaceID, staffID int, in, out time.Time, reason string, by ShiftActor) (int, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockStaff(ctx, tx, workspaceID, staffID); err != nil {
		return 0, err
	}
	if found, err := overlaps(ctx, tx, staffID, 0, in, &out); err != nil {
		return 0, fmt.Errorf("check overlap: %w", err)
	} else if found {
		return 0, ErrShiftOverlap
	}
	var id int
	if err := tx.QueryRow(ctx, `
		INSERT INTO time_entries (staff_id, clock_in, clock_out, reviewed_at, reviewed_by)
		VALUES ($1, $2, $3, NOW(), $4) RETURNING id`, staffID, in, out, nullID(by.UserID)).Scan(&id); err != nil {
		return 0, fmt.Errorf("add shift: %w", err)
	}
	if err := recordChange(ctx, tx, workspaceID, id, domain.ShiftAdded, nil, nil, in, &out, reason, by); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

// MarkShiftReviewed marks a finished shift's hours as checked. Marking a
// shift that is already reviewed at this version changes nothing. A shift
// that overlaps another of the person's shifts gets ErrShiftOverlap: its
// hours would be paid twice.
func MarkShiftReviewed(ctx context.Context, db ShiftDB, workspaceID, entryID, version int, by ShiftActor) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var in time.Time
	var out *time.Time
	var current int
	var reviewed bool
	err = tx.QueryRow(ctx, `
		SELECT t.clock_in, t.clock_out, t.version, t.reviewed_at IS NOT NULL
		FROM time_entries t JOIN staff s ON s.id = t.staff_id
		WHERE t.id = $1 AND s.workspace_id = $2 FOR UPDATE OF t`, entryID, workspaceID).Scan(&in, &out, &current, &reviewed)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("find shift: %w", err)
	}
	switch {
	case current != version:
		return ErrShiftChanged
	case out == nil:
		return ErrShiftOpen
	case reviewed:
		return nil
	}
	var staffID int
	if err := tx.QueryRow(ctx, `SELECT staff_id FROM time_entries WHERE id = $1`, entryID).Scan(&staffID); err != nil {
		return fmt.Errorf("shift staff: %w", err)
	}
	if found, err := overlaps(ctx, tx, staffID, entryID, in, out); err != nil {
		return fmt.Errorf("check overlap: %w", err)
	} else if found {
		return ErrShiftOverlap
	}
	if _, err := tx.Exec(ctx, `UPDATE time_entries SET reviewed_at = NOW(), reviewed_by = $2 WHERE id = $1`,
		entryID, nullID(by.UserID)); err != nil {
		return fmt.Errorf("review shift: %w", err)
	}
	if err := recordChange(ctx, tx, workspaceID, entryID, domain.ShiftReviewed, &in, out, in, out, "", by); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func recordChange(ctx context.Context, tx pgx.Tx, workspaceID, entryID int, kind string, oldIn, oldOut *time.Time, in time.Time, out *time.Time, reason string, by ShiftActor) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO time_entry_changes (workspace_id, entry_id, kind, old_clock_in, old_clock_out,
		       new_clock_in, new_clock_out, reason, actor_user_id, actor_email)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		workspaceID, entryID, kind, oldIn, oldOut, in, out, strings.TrimSpace(reason), nullID(by.UserID), by.Email); err != nil {
		return fmt.Errorf("record shift change: %w", err)
	}
	return nil
}

func nullID(id int) *int {
	if id <= 0 {
		return nil
	}
	return &id
}

// ShiftStaff lists workspaceID's staff (ID and name, active first) for
// adding a missed shift. Inactive staff are included: they may have
// worked in the week being reviewed.
func ShiftStaff(ctx context.Context, db ShiftDB, workspaceID int) ([]domain.StaffPay, error) {
	rows, err := db.Query(ctx, `
		SELECT id, concat_ws(' ', first_name, NULLIF(middle_name, ''), last_name), status
		FROM staff WHERE workspace_id = $1
		ORDER BY status <> 'active', last_name, first_name, id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("shift staff: %w", err)
	}
	defer rows.Close()
	var out []domain.StaffPay
	for rows.Next() {
		var s domain.StaffPay
		if err := rows.Scan(&s.ID, &s.Name, &s.Status); err != nil {
			return nil, fmt.Errorf("scan shift staff: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
