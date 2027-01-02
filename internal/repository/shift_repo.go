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
	// Update changes a shift's staff, times, position and notes, and says
	// whether staff still see it. A published shift given to someone else or
	// moved to other times goes back to draft until it is republished; one
	// that only got a new note or position stays published (#1692).
	Update(ctx context.Context, s domain.Shift) (published bool, err error)
	Delete(ctx context.Context, workspaceID, id int) error
	// Publish marks every draft starting in [from, to) as published, records
	// the publication (rec.WeekStart, rec.ActorEmail, rec.Acknowledged) when
	// anything was published, and says how many.
	Publish(ctx context.Context, workspaceID int, from, to time.Time, rec domain.SchedulePublication, actorID int) (int, error)
	// LastPublication returns the latest publication of the week starting
	// weekStart, or nil if it was never published.
	LastPublication(ctx context.Context, workspaceID int, weekStart time.Time) (*domain.SchedulePublication, error)
	// CopyDrafts adds the shifts as drafts in one step, in the order given,
	// and returns the step's number with the shifts it added. A shift is
	// left out when its person is no longer active or already has a shift at
	// any of the same time, including one added earlier in the same step.
	// So nothing existing is replaced, nobody is booked twice, and a copy
	// sent twice is there once. Two copies running together wait for each
	// other.
	CopyDrafts(ctx context.Context, workspaceID int, shifts []domain.Shift, userID int) (batch int, added []domain.Shift, err error)
	// CopyBatch returns the shifts still carrying a copy step's number.
	CopyBatch(ctx context.Context, workspaceID, batch int) ([]domain.Shift, error)
	// UndoCopy removes a copy step's shifts that are still drafts and were
	// not changed since, and says how many it removed and how many it kept.
	UndoCopy(ctx context.Context, workspaceID, batch int) (removed, kept int, err error)
	// Rules and SaveRules read and replace the open hours and rules a week
	// is checked against.
	Rules(ctx context.Context, workspaceID int) (domain.ScheduleRules, error)
	SaveRules(ctx context.Context, workspaceID int, r domain.ScheduleRules) error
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
		SELECT $1, st.id, $3, $4, $5, $6, $7 FROM staff st
		WHERE st.workspace_id = $1 AND st.id = $2
		  AND COALESCE(NULLIF(st.status, ''), 'active') = 'active'
		RETURNING id`, s.WorkspaceID, s.StaffID, s.Start, s.End, s.Position, s.Notes, nullIfZero(userID)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("create shift: %w", err)
	}
	return id, nil
}

func (r *shiftRepository) Update(ctx context.Context, s domain.Shift) (bool, error) {
	var published bool
	err := r.repos.DB.QueryRow(ctx, `
		UPDATE shifts SET staff_id = st.id, starts_at = $4, ends_at = $5, position = $6, notes = $7,
		       published_at = CASE WHEN shifts.staff_id = st.id AND shifts.starts_at = $4 AND shifts.ends_at = $5
		                           THEN shifts.published_at END,
		       updated_at = NOW()
		FROM staff st
		WHERE shifts.workspace_id = $1 AND shifts.id = $2 AND st.workspace_id = $1 AND st.id = $3
		  AND (st.id = shifts.staff_id OR COALESCE(NULLIF(st.status, ''), 'active') = 'active')
		RETURNING shifts.published_at IS NOT NULL`,
		s.WorkspaceID, s.ID, s.StaffID, s.Start, s.End, s.Position, s.Notes).Scan(&published)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("update shift: %w", err)
	}
	return published, nil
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

func (r *shiftRepository) Publish(ctx context.Context, workspaceID int, from, to time.Time, rec domain.SchedulePublication, actorID int) (int, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE shifts SET published_at = NOW()
		WHERE workspace_id = $1 AND starts_at >= $2 AND starts_at < $3 AND published_at IS NULL`, workspaceID, from, to)
	if err != nil {
		return 0, fmt.Errorf("publish shifts: %w", err)
	}
	n := int(tag.RowsAffected())
	if n == 0 {
		return 0, nil // a repeated publish records nothing
	}
	var actor *int
	if actorID > 0 {
		actor = &actorID
	}
	if rec.Acknowledged == nil {
		rec.Acknowledged = []string{}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO schedule_publications (workspace_id, week_start, actor_user_id, actor_email, shift_count, acknowledged)
		VALUES ($1, $2::date, $3, $4, (SELECT count(*) FROM shifts WHERE workspace_id = $1 AND starts_at >= $5 AND starts_at < $6), $7)`,
		workspaceID, rec.WeekStart.Format(time.DateOnly), actor, rec.ActorEmail, from, to, rec.Acknowledged); err != nil {
		return 0, fmt.Errorf("record publication: %w", err)
	}
	return n, tx.Commit(ctx)
}

func (r *shiftRepository) LastPublication(ctx context.Context, workspaceID int, weekStart time.Time) (*domain.SchedulePublication, error) {
	p := domain.SchedulePublication{}
	err := r.repos.DB.QueryRow(ctx, `
		SELECT week_start, published_at, actor_email, shift_count, acknowledged
		FROM schedule_publications WHERE workspace_id = $1 AND week_start = $2::date
		ORDER BY id DESC LIMIT 1`, workspaceID, weekStart.Format(time.DateOnly)).
		Scan(&p.WeekStart, &p.PublishedAt, &p.ActorEmail, &p.Shifts, &p.Acknowledged)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("last publication: %w", err)
	}
	return &p, nil
}

func (r *shiftRepository) CopyDrafts(ctx context.Context, workspaceID int, shifts []domain.Shift, userID int) (int, []domain.Shift, error) {
	if len(shifts) == 0 {
		return 0, nil, nil
	}
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// The same lock as shifts added from a list, which follow the same
	// rule: whoever comes second sees what the first one added.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('list_import:' || $1::bigint::text, 0))`, workspaceID); err != nil {
		return 0, nil, fmt.Errorf("lock shift copy: %w", err)
	}
	var batch int
	if err := tx.QueryRow(ctx, `SELECT nextval('shift_copy_batches')`).Scan(&batch); err != nil {
		return 0, nil, fmt.Errorf("shift copy number: %w", err)
	}
	// One statement per shift, sent together: each sees the copies before
	// it, so two copies in one step can't book a person twice either.
	queue := &pgx.Batch{}
	for _, s := range shifts {
		queue.Queue(`
			INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at, position, notes, created_by, copy_batch)
			SELECT $1::bigint, st.id, $3::timestamptz, $4::timestamptz, $5, $6, $7, $8 FROM staff st
			WHERE st.workspace_id = $1::bigint AND st.id = $2 AND COALESCE(NULLIF(st.status, ''), 'active') = 'active'
			  AND NOT EXISTS (
				SELECT 1 FROM shifts o WHERE o.workspace_id = $1::bigint AND o.staff_id = st.id
				  AND o.starts_at < $4::timestamptz AND o.ends_at > $3::timestamptz)
			RETURNING id, staff_id, starts_at, ends_at`,
			workspaceID, s.StaffID, s.Start, s.End, s.Position, s.Notes, nullIfZero(userID), batch)
	}
	results := tx.SendBatch(ctx, queue)
	var added []domain.Shift
	for range shifts {
		s := domain.Shift{WorkspaceID: workspaceID}
		err := results.QueryRow().Scan(&s.ID, &s.StaffID, &s.Start, &s.End)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // left out
		}
		if err != nil {
			results.Close()
			return 0, nil, fmt.Errorf("copy shift: %w", err)
		}
		added = append(added, s)
	}
	if err := results.Close(); err != nil {
		return 0, nil, fmt.Errorf("copy shifts: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, fmt.Errorf("commit: %w", err)
	}
	return batch, added, nil
}

func (r *shiftRepository) CopyBatch(ctx context.Context, workspaceID, batch int) ([]domain.Shift, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT `+shiftColumns+`
		FROM shifts s JOIN staff st ON st.id = s.staff_id
		WHERE s.workspace_id = $1 AND s.copy_batch = $2
		ORDER BY s.starts_at, s.id`, workspaceID, batch)
	if err != nil {
		return nil, fmt.Errorf("list copied shifts: %w", err)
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

func (r *shiftRepository) UndoCopy(ctx context.Context, workspaceID, batch int) (int, int, error) {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// A shift someone published or edited is theirs now: undo leaves it.
	tag, err := tx.Exec(ctx, `
		DELETE FROM shifts WHERE workspace_id = $1 AND copy_batch = $2
		  AND published_at IS NULL AND updated_at = created_at`, workspaceID, batch)
	if err != nil {
		return 0, 0, fmt.Errorf("undo shift copy: %w", err)
	}
	var kept int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM shifts WHERE workspace_id = $1 AND copy_batch = $2`, workspaceID, batch).Scan(&kept); err != nil {
		return 0, 0, fmt.Errorf("count kept shifts: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit: %w", err)
	}
	return int(tag.RowsAffected()), kept, nil
}
