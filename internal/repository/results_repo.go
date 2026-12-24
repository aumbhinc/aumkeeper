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
		        WHERE s.workspace_id = $1 AND t.clock_in >= $2 AND t.clock_in < $3)`,
		ws, start, end, routines.BasisAdvice, zone).
		Scan(&p.Required, &p.OnTime, &p.Missed, &p.Repairs, &p.RepairsDone, &p.ClockDays)
	if err != nil {
		return p, fmt.Errorf("period records: %w", err)
	}
	return p, nil
}

// BooksMonth reads the calendar month that holds day from the posted
// journals. A whole month, because rent and pay fall on single days: four
// weeks can hold two of them or none. Revenue and other income are credits,
// costs and expenses debits, so credits less debits is the profit.
func (r *RoutineRepository) BooksMonth(ctx context.Context, ws int, day time.Time) (domain.BooksMonth, error) {
	first := time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
	out := domain.BooksMonth{Month: first}
	err := r.repos.DB.QueryRow(ctx, `
		SELECT COALESCE(sum(l.credit_cents - l.debit_cents), 0)::bigint,
		       COALESCE(sum(l.debit_cents - l.credit_cents) FILTER (WHERE a.account_group IN (6, 8)), 0)::bigint,
		       COALESCE(bool_or(a.account_group = 4), false), COALESCE(bool_or(a.account_group IN (6, 8)), false)
		FROM accounting_journals j
		JOIN accounting_lines l ON l.workspace_id = j.workspace_id AND l.journal_id = j.id
		JOIN accounting_accounts a ON a.workspace_id = l.workspace_id AND a.id = l.account_id
		WHERE j.workspace_id = $1 AND j.posted AND j.entry_date >= $2::date AND j.entry_date < $3::date AND a.account_group >= 4`,
		ws, first.Format(time.DateOnly), first.AddDate(0, 1, 0).Format(time.DateOnly)).
		Scan(&out.ProfitCents, &out.BillsCents, &out.HasSales, &out.HasBills)
	if err != nil {
		return out, fmt.Errorf("books month: %w", err)
	}
	return out, nil
}
