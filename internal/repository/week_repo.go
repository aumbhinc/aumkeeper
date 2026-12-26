package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/routines"

	"github.com/jackc/pgx/v5"
)

// weekRows is how many lines of each problem a report lists.
const weekRows = 10

// WeekProblems reads what [start, end) left unsolved. Repairs are those
// still open now, whenever they were asked for. Read-only (#1428).
func (r *RoutineRepository) WeekProblems(ctx context.Context, ws int, start, end time.Time) (domain.WeekProblems, error) {
	var out domain.WeekProblems
	fail := func(err error) (domain.WeekProblems, error) { return out, fmt.Errorf("week problems: %w", err) }
	const repairs = ` FROM tasks t WHERE t.workspace_id = $1 AND t.status IN ('todo', 'in_progress', 'submitted')
		AND EXISTS (SELECT 1 FROM routine_rounds d WHERE d.workspace_id = $1 AND d.task_id = t.id)`
	if err := r.repos.DB.QueryRow(ctx, `SELECT count(*)`+repairs, ws).Scan(&out.RepairCount); err != nil {
		return fail(err)
	}
	rows, err := r.repos.DB.Query(ctx, `SELECT t.title, t.created_at, t.priority = 'critical'`+repairs+` ORDER BY (t.priority = 'critical') DESC, t.created_at, t.id LIMIT $2`, ws, weekRows)
	if err != nil {
		return fail(err)
	}
	if out.Repairs, err = pgx.CollectRows(rows, pgx.RowToStructByPos[domain.OpenRepair]); err != nil {
		return fail(err)
	}
	count := func(where string, args ...any) ([]domain.TitleCount, error) {
		rows, err := r.repos.DB.Query(ctx, `SELECT title, count(*) FROM routine_rounds WHERE workspace_id = $1 AND `+where+`
			GROUP BY title ORDER BY count(*) DESC, title LIMIT 10`, append([]any{ws, start, end}, args...)...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.TitleCount])
	}
	if out.Missed, err = count(`due_at >= $2 AND due_at < $3 AND status = 'missed' AND report = '' AND basis <> $4`, routines.BasisAdvice); err != nil {
		return fail(err)
	}
	if out.Overdue, err = count(`due_at < $3 AND $2::timestamptz IS NOT NULL AND status = 'open' AND report = '' AND basis <> $4`, routines.BasisAdvice); err != nil {
		return fail(err)
	}
	if out.Reports, err = count(`occurs_at < $3 AND $2::timestamptz IS NOT NULL AND status = 'open' AND report <> ''`); err != nil {
		return fail(err)
	}
	if out.OutOfRange, err = count(`done_at >= $2 AND done_at < $3 AND out_of_range`); err != nil {
		return fail(err)
	}
	return out, nil
}

// LaborCost prices the hours clocked in [start, end) at each person's
// hourly wage today. Read-only.
func (r *RoutineRepository) LaborCost(ctx context.Context, ws int, start, end time.Time) (domain.LaborCost, error) {
	var out domain.LaborCost
	err := r.repos.DB.QueryRow(ctx, `
		SELECT COALESCE(round(sum(100 * COALESCE(s.wage, 0) * extract(epoch FROM LEAST(COALESCE(t.clock_out, $3), $3) - GREATEST(t.clock_in, $2)) / 3600)), 0)::bigint,
		       COALESCE(bool_and(COALESCE(s.payment_frequency, '') = 'hourly' AND COALESCE(s.wage, 0) > 0), false)
		FROM time_entries t JOIN staff s ON s.id = t.staff_id
		WHERE s.workspace_id = $1 AND t.clock_in < $3 AND COALESCE(t.clock_out, $3) > $2`, ws, start, end).Scan(&out.Cents, &out.Known)
	if err != nil {
		return out, fmt.Errorf("labor cost: %w", err)
	}
	return out, nil
}

// ScheduledShift is one published shift: the job, not who.
type ScheduledShift struct {
	StaffID    int
	Job        string
	Start, End time.Time
}

// Scheduled lists the published shifts that touch [from, to). The job is
// the shift's own, or the person's title.
func (r *RoutineRepository) Scheduled(ctx context.Context, ws int, from, to time.Time) ([]ScheduledShift, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT s.staff_id, COALESCE(NULLIF(trim(s.position), ''), st.job_role, ''), s.starts_at, s.ends_at
		FROM shifts s JOIN staff st ON st.id = s.staff_id AND st.workspace_id = s.workspace_id
		WHERE s.workspace_id = $1 AND s.published_at IS NOT NULL AND st.status = 'active'
		  AND s.starts_at >= $2::timestamptz - INTERVAL '24 hours' AND s.starts_at < $3 AND s.ends_at > $2
		ORDER BY s.starts_at, s.id`, ws, from, to)
	if err != nil {
		return nil, fmt.Errorf("scheduled: %w", err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ScheduledShift])
	if err != nil {
		return nil, fmt.Errorf("scheduled: %w", err)
	}
	return list, nil
}
