package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/routines"
)

// RoutinesStarted is when the owner first turned a routine on, or zero.
func (r *RoutineRepository) RoutinesStarted(ctx context.Context, ws int) (time.Time, error) {
	var at *time.Time
	err := r.repos.DB.QueryRow(ctx, `SELECT min(approved_at) FROM routines WHERE workspace_id = $1`, ws).Scan(&at)
	if err != nil {
		return time.Time{}, fmt.Errorf("routines started: %w", err)
	}
	if at == nil {
		return time.Time{}, nil
	}
	return *at, nil
}

// PeriodRecords counts what the reports don't: checks, repairs, days worked
// and what the books hold, in [start, end) and on [from, to]. It names no
// person. Read-only (#1428).
func (r *RoutineRepository) PeriodRecords(ctx context.Context, ws int, from, to, start, end time.Time, zone string) (domain.PeriodRecords, error) {
	var p domain.PeriodRecords
	err := r.repos.DB.QueryRow(ctx, `
		WITH due AS (
		    SELECT status, done_at, due_at FROM routine_rounds
		    WHERE workspace_id = $1 AND due_at >= $4 AND due_at < $5 AND basis <> $6 AND report = ''
		), repairs AS (
		    SELECT DISTINCT t.id, t.created_at, t.completed_at, t.status FROM tasks t JOIN routine_rounds d ON d.task_id = t.id
		    WHERE t.workspace_id = $1 AND d.workspace_id = $1 AND t.created_at >= $4 AND t.created_at < $5
		), books AS (
		    SELECT a.account_group AS g, sum(l.credit_cents - l.debit_cents)::bigint AS cents
		    FROM accounting_journals j
		    JOIN accounting_lines l ON l.workspace_id = j.workspace_id AND l.journal_id = j.id
		    JOIN accounting_accounts a ON a.workspace_id = l.workspace_id AND a.id = l.account_id
		    WHERE j.workspace_id = $1 AND j.posted AND j.entry_date BETWEEN $2::date AND $3::date AND a.account_group >= 4
		    GROUP BY 1)
		SELECT (SELECT count(*) FROM due), (SELECT count(*) FROM due WHERE done_at <= due_at), (SELECT count(*) FROM due WHERE status = 'missed'),
		       (SELECT count(*) FROM repairs), (SELECT count(*) FROM repairs WHERE status = 'done' AND completed_at < $5),
		       (SELECT count(DISTINCT (t.clock_in AT TIME ZONE $7)::date) FROM time_entries t JOIN staff s ON s.id = t.staff_id
		        WHERE s.workspace_id = $1 AND t.clock_in >= $4 AND t.clock_in < $5),
		       COALESCE((SELECT sum(cents) FROM books), 0)::bigint, EXISTS (SELECT 1 FROM books WHERE g = 4) AND EXISTS (SELECT 1 FROM books WHERE g IN (6, 8))`,
		ws, from.Format(time.DateOnly), to.Format(time.DateOnly), start, end, routines.BasisAdvice, zone).
		Scan(&p.Required, &p.OnTime, &p.Missed, &p.Repairs, &p.RepairsDone, &p.ClockDays, &p.BooksProfitCents, &p.HasExpenses)
	if err != nil {
		return p, fmt.Errorf("period records: %w", err)
	}
	return p, nil
}
