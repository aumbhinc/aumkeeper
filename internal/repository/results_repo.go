package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/routines"
)

// RoutinesStarted is when the owner turned on most of what runs now, or
// zero when nothing runs. The middle one decides, so that trying a single
// routine months earlier doesn't fix the starting point.
func (r *RoutineRepository) RoutinesStarted(ctx context.Context, ws int) (time.Time, error) {
	var at *time.Time
	err := r.repos.DB.QueryRow(ctx, `SELECT percentile_disc(0.5) WITHIN GROUP (ORDER BY approved_at) FROM routines WHERE workspace_id = $1 AND status = 'active'`, ws).Scan(&at)
	if err != nil {
		return time.Time{}, fmt.Errorf("routines started: %w", err)
	}
	if at == nil {
		return time.Time{}, nil
	}
	return *at, nil
}

// PeriodRecords counts what the reports don't: checks, repairs and days
// worked in [start, end). It names no person. Read-only (#1428).
func (r *RoutineRepository) PeriodRecords(ctx context.Context, ws int, start, end time.Time, zone string) (domain.PeriodRecords, error) {
	var p domain.PeriodRecords
	err := r.repos.DB.QueryRow(ctx, `
		WITH due AS (
		    SELECT status, done_at, due_at FROM routine_rounds
		    WHERE workspace_id = $1 AND due_at >= $2 AND due_at < $3 AND basis <> $4 AND report = ''
		), repairs AS (
		    SELECT DISTINCT t.id, t.created_at, t.completed_at, t.status FROM tasks t JOIN routine_rounds d ON d.task_id = t.id
		    WHERE t.workspace_id = $1 AND d.workspace_id = $1 AND t.created_at >= $2 AND t.created_at < $3
		)
		SELECT (SELECT count(*) FROM due), (SELECT count(*) FROM due WHERE done_at <= due_at), (SELECT count(*) FROM due WHERE status = 'missed'),
		       (SELECT count(*) FROM repairs), (SELECT count(*) FROM repairs WHERE status = 'done' AND completed_at < $3),
		       (SELECT count(DISTINCT (t.clock_in AT TIME ZONE $5)::date) FROM time_entries t JOIN staff s ON s.id = t.staff_id
		        WHERE s.workspace_id = $1 AND t.clock_in >= $2 AND t.clock_in < $3),
		       (SELECT count(*) FROM time_entries t JOIN staff s ON s.id = t.staff_id
		        WHERE s.workspace_id = $1 AND t.clock_in < $3 AND COALESCE(t.clock_out, $3) > $2 AND COALESCE(t.clock_out, $3) - t.clock_in > INTERVAL '16 hours'),
		       (SELECT count(DISTINCT (created_at AT TIME ZONE $5)::date) FROM stock_movements
		        WHERE workspace_id = $1 AND reason = $6 AND change < 0 AND created_at >= $2 AND created_at < $3),
		       (SELECT min(order_date) FROM orders WHERE workspace_id = $1 AND total > 0 AND status = 'fulfilled'),
		       (SELECT count(*) FROM routine_rounds WHERE workspace_id = $1 AND occurs_at >= $2 AND occurs_at < $3)`,
		ws, start, end, routines.BasisAdvice, zone, domain.StockDamaged).
		Scan(&p.Required, &p.OnTime, &p.Missed, &p.Repairs, &p.RepairsDone, &p.ClockDays, &p.LongShifts, &p.WasteDays, &p.FirstSale, &p.Rounds)
	if err != nil {
		return p, fmt.Errorf("period records: %w", err)
	}
	return p, nil
}
