package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgconn"
)

// ErrUnpaidHours is returned by MarkPaid when a line of the run has hours and
// no pay.
var ErrUnpaidHours = errors.New("pay run has a line with hours and no pay")

// ErrPayRunOverlap is returned by Create when the workspace already has a run
// whose period overlaps the new one but starts on a different date.
var ErrPayRunOverlap = errors.New("pay run period overlaps an existing pay run")

type PayrollRepository interface {
	// StaffPay returns every staff member's pay settings.
	StaffPay(ctx context.Context, workspaceID int) ([]domain.StaffPay, error)
	// HoursStamp summarizes the shifts around a period, for PayrollRun.HoursStamp.
	HoursStamp(ctx context.Context, workspaceID int, start, end time.Time) (string, error)
	// Create stores a draft run and its lines. ErrDuplicate if the
	// workspace already has a run starting on that date; ErrPayRunOverlap if
	// an existing run starting on another date covers any of the same days.
	// It holds the pay period lock (#541) for both checks and the insert; a
	// run with a HoursStamp is refused with ErrHoursChanged if the period's
	// shifts changed since the stamp.
	Create(ctx context.Context, run domain.PayrollRun, createdBy int) (domain.PayrollRun, error)
	// List returns recent runs, newest period first, with lines.
	List(ctx context.Context, workspaceID, limit int) ([]domain.PayrollRun, error)
	// MarkPaid marks a draft run paid. ErrNotFound; ErrStatusChange if paid;
	// ErrUnpaidHours if a line has hours and no pay.
	MarkPaid(ctx context.Context, workspaceID, runID int, paidOn time.Time) error
	// DeleteDraft deletes a draft run. ErrNotFound; ErrStatusChange if paid.
	DeleteDraft(ctx context.Context, workspaceID, runID int) error
}

type payrollRepository struct {
	repos *Repositories
}

func NewPayrollRepository(r *Repositories) PayrollRepository {
	return &payrollRepository{repos: r}
}

func (r *payrollRepository) StaffPay(ctx context.Context, workspaceID int) ([]domain.StaffPay, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, concat_ws(' ', first_name, NULLIF(middle_name, ''), NULLIF(last_name, '')), status,
		       COALESCE(wage, 0)::float8, COALESCE(payment_frequency, '')
		FROM staff WHERE workspace_id = $1
		ORDER BY last_name, first_name, id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("staff pay: %w", err)
	}
	defer rows.Close()
	var out []domain.StaffPay
	for rows.Next() {
		var s domain.StaffPay
		if err := rows.Scan(&s.ID, &s.Name, &s.Status, &s.Wage, &s.Frequency); err != nil {
			return nil, fmt.Errorf("scan staff pay: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *payrollRepository) HoursStamp(ctx context.Context, workspaceID int, start, end time.Time) (string, error) {
	return hoursStamp(ctx, r.repos.DB, workspaceID, start, end)
}

func (r *payrollRepository) Create(ctx context.Context, run domain.PayrollRun, createdBy int) (domain.PayrollRun, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return run, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// The pay period lock (#541) is held until commit, so the overlap check
	// (#582), the hours check and the insert cannot interleave with another
	// save or a shift correction in this workspace.
	if err := lockPayPeriod(ctx, tx, run.WorkspaceID); err != nil {
		return run, err
	}
	// Dates are inclusive, so runs overlap when each starts on or before the
	// other's last day.
	var sameStart, otherStart bool
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(bool_or(period_start = $2), false), COALESCE(bool_or(period_start <> $2), false)
		FROM payroll_runs
		WHERE workspace_id = $1 AND period_start <= $3 AND period_end >= $2`,
		run.WorkspaceID, run.PeriodStart, run.PeriodEnd,
	).Scan(&sameStart, &otherStart); err != nil {
		return run, fmt.Errorf("check overlap: %w", err)
	}
	if sameStart {
		return run, ErrDuplicate
	}
	if otherStart {
		return run, ErrPayRunOverlap
	}
	if run.HoursStamp != "" {
		now, err := hoursStamp(ctx, tx, run.WorkspaceID, run.PeriodStart, run.PeriodEnd)
		if err != nil {
			return run, err
		}
		if now != run.HoursStamp {
			return run, ErrHoursChanged
		}
	}

	var by any
	if createdBy > 0 {
		by = createdBy
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO payroll_runs (workspace_id, period_start, period_end, status, total_gross, created_by)
		VALUES ($1, $2, $3, 'draft', $4, $5)
		RETURNING id, created_at`,
		run.WorkspaceID, run.PeriodStart, run.PeriodEnd, run.TotalGross, by,
	).Scan(&run.ID, &run.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return run, ErrDuplicate
		}
		return run, fmt.Errorf("insert run: %w", err)
	}
	for _, l := range run.Lines {
		var staff any
		if l.StaffID > 0 {
			staff = l.StaffID
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO payroll_lines (run_id, staff_id, name, pay_type, rate, regular_hours, overtime_hours, gross, note)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			run.ID, staff, l.Name, l.PayType, l.Rate, l.RegularHours, l.OvertimeHours, l.Gross, l.Note); err != nil {
			return run, fmt.Errorf("insert line: %w", err)
		}
	}
	run.Status = domain.PayrollDraft
	return run, tx.Commit(ctx)
}

func (r *payrollRepository) List(ctx context.Context, workspaceID, limit int) ([]domain.PayrollRun, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, workspace_id, period_start, period_end, status, paid_on, total_gross::float8, created_at
		FROM payroll_runs WHERE workspace_id = $1
		ORDER BY period_start DESC LIMIT $2`, workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	var out []domain.PayrollRun
	index := map[int]int{}
	var ids []int
	for rows.Next() {
		var run domain.PayrollRun
		var paid *time.Time
		if err := rows.Scan(&run.ID, &run.WorkspaceID, &run.PeriodStart, &run.PeriodEnd, &run.Status, &paid, &run.TotalGross, &run.CreatedAt); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan run: %w", err)
		}
		if paid != nil {
			run.PaidOn = *paid
		}
		index[run.ID] = len(out)
		ids = append(ids, run.ID)
		out = append(out, run)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return out, err
	}

	lines, err := r.repos.DB.Query(ctx, `
		SELECT run_id, COALESCE(staff_id, 0), name, pay_type, rate::float8, regular_hours::float8,
		       overtime_hours::float8, gross::float8, note
		FROM payroll_lines WHERE run_id = ANY($1) ORDER BY id`, ids)
	if err != nil {
		return nil, fmt.Errorf("list lines: %w", err)
	}
	defer lines.Close()
	for lines.Next() {
		var runID int
		var l domain.PayrollLine
		if err := lines.Scan(&runID, &l.StaffID, &l.Name, &l.PayType, &l.Rate, &l.RegularHours, &l.OvertimeHours, &l.Gross, &l.Note); err != nil {
			return nil, fmt.Errorf("scan line: %w", err)
		}
		run := &out[index[runID]]
		run.Lines = append(run.Lines, l)
	}
	return out, lines.Err()
}

// MarkPaid pays a draft run. The unpaid-hours check (a line with hours and no
// gross pay) sits in the same UPDATE, so it covers every run and cannot be
// raced by a later change.
func (r *payrollRepository) MarkPaid(ctx context.Context, workspaceID, runID int, paidOn time.Time) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE payroll_runs SET status = 'paid', paid_on = $3, updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2 AND status = 'draft'
		  AND NOT EXISTS (SELECT 1 FROM payroll_lines
		                  WHERE run_id = payroll_runs.id
		                    AND regular_hours + overtime_hours > 0 AND gross <= 0)`, runID, workspaceID, paidOn)
	if err != nil {
		return fmt.Errorf("mark paid: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	if err := r.missingOrFinal(ctx, workspaceID, runID); !errors.Is(err, ErrStatusChange) {
		return err
	}
	// Still a draft, so it was the pay check that stopped the update.
	var draft bool
	if err := r.repos.DB.QueryRow(ctx,
		`SELECT status = 'draft' FROM payroll_runs WHERE id = $1 AND workspace_id = $2`,
		runID, workspaceID).Scan(&draft); err != nil {
		return fmt.Errorf("find run: %w", err)
	}
	if draft {
		return ErrUnpaidHours
	}
	return ErrStatusChange
}

func (r *payrollRepository) DeleteDraft(ctx context.Context, workspaceID, runID int) error {
	tag, err := r.repos.DB.Exec(ctx, `
		DELETE FROM payroll_runs WHERE id = $1 AND workspace_id = $2 AND status = 'draft'`, runID, workspaceID)
	if err != nil {
		return fmt.Errorf("delete run: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	return r.missingOrFinal(ctx, workspaceID, runID)
}

func (r *payrollRepository) missingOrFinal(ctx context.Context, workspaceID, runID int) error {
	var exists bool
	if err := r.repos.DB.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM payroll_runs WHERE id = $1 AND workspace_id = $2)`,
		runID, workspaceID).Scan(&exists); err != nil {
		return fmt.Errorf("find run: %w", err)
	}
	if !exists {
		return ErrNotFound
	}
	return ErrStatusChange
}
