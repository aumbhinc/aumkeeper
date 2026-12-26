package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Target errors.
var (
	// ErrTargetForbidden: only owners and admins set, approve or revise targets.
	ErrTargetForbidden = errors.New("only owners and admins can change targets")
	// ErrTargetApproved: saving never overwrites an approved target; use Revise.
	ErrTargetApproved = errors.New("this target is approved; revise it instead")
	// ErrTargetNotApproved: only an approved target is revised.
	ErrTargetNotApproved = errors.New("only an approved target is revised")
	// ErrTargetOwner: the owner of a target must belong to the workspace.
	ErrTargetOwner = errors.New("the target's owner is not in this workspace")
	// ErrTargetUnchanged: a revision must change the target or the budget.
	ErrTargetUnchanged = errors.New("nothing to revise")
)

// TargetInput is what an owner or admin enters for a target.
type TargetInput struct {
	Measure       string
	BaselineCents *int64
	TargetCents   int64
	BudgetCents   *int64
	PeriodStart   time.Time
	PeriodEnd     time.Time
	OwnerUserID   int
}

// TargetRepository stores targets. Every method is scoped to one workspace.
type TargetRepository interface {
	// Save makes a draft target, or updates the draft already saved for the
	// same measure and period, so saving again never duplicates. It never
	// changes an approved target (ErrTargetApproved).
	Save(ctx context.Context, workspaceID, userID int, in TargetInput) (domain.Target, error)
	// Approve approves a draft. Approving an approved target changes nothing.
	Approve(ctx context.Context, workspaceID, userID, id int) error
	// Revise changes an approved target's value and budget and records who
	// did it and why.
	Revise(ctx context.Context, workspaceID, userID, id int, targetCents int64, budgetCents *int64, reason string) error
	// List returns the workspace's targets, latest period first.
	List(ctx context.Context, workspaceID int) ([]domain.Target, error)
}

type targetRepository struct{ repos *Repositories }

func NewTargetRepository(r *Repositories) TargetRepository { return &targetRepository{repos: r} }

const targetColumns = `t.id, t.workspace_id, t.measure, t.baseline_cents, t.target_cents, t.budget_cents,
	t.period_start, t.period_end, COALESCE(t.owner_user_id, 0), COALESCE(NULLIF(u.full_name, ''), u.email, ''),
	t.status, COALESCE(t.approved_by, 0), t.approved_at, t.updated_at,
	(SELECT count(*) FROM workspace_target_changes c WHERE c.target_id = t.id AND c.action = 'revised')`

const targetFrom = `FROM workspace_targets t LEFT JOIN users u ON u.id = t.owner_user_id`

func scanTarget(row interface{ Scan(...any) error }) (domain.Target, error) {
	var t domain.Target
	err := row.Scan(&t.ID, &t.WorkspaceID, &t.Measure, &t.BaselineCents, &t.TargetCents, &t.BudgetCents,
		&t.PeriodStart, &t.PeriodEnd, &t.OwnerUserID, &t.OwnerName,
		&t.Status, &t.ApprovedBy, &t.ApprovedAt, &t.UpdatedAt, &t.Revisions)
	return t, err
}

// begin starts a transaction and checks the user is an owner or
// admin of the workspace.
func (r *targetRepository) begin(ctx context.Context, workspaceID, userID int) (pgx.Tx, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	var ok bool
	if err := tx.QueryRow(ctx, launchManagerSQL, workspaceID, userID).Scan(&ok); err != nil {
		tx.Rollback(ctx)
		return nil, err
	}
	if !ok {
		tx.Rollback(ctx)
		return nil, ErrTargetForbidden
	}
	return tx, nil
}

func (r *targetRepository) Save(ctx context.Context, workspaceID, userID int, in TargetInput) (domain.Target, error) {
	tx, err := r.begin(ctx, workspaceID, userID)
	if err != nil {
		return domain.Target{}, err
	}
	defer tx.Rollback(ctx)

	var member bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 AND role <> 'accountant')`,
		workspaceID, in.OwnerUserID).Scan(&member); err != nil {
		return domain.Target{}, err
	}
	if !member {
		return domain.Target{}, ErrTargetOwner
	}

	var id int
	err = tx.QueryRow(ctx, `
		INSERT INTO workspace_targets (workspace_id, measure, baseline_cents, target_cents, budget_cents,
			period_start, period_end, owner_user_id, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (workspace_id, measure, period_start, period_end) DO NOTHING
		RETURNING id`,
		workspaceID, in.Measure, in.BaselineCents, in.TargetCents, in.BudgetCents,
		in.PeriodStart, in.PeriodEnd, in.OwnerUserID, userID).Scan(&id)
	switch {
	case err == nil:
		if _, err := tx.Exec(ctx, `INSERT INTO workspace_target_changes
			(workspace_id, target_id, action, changed_by, new_target_cents, new_budget_cents)
			VALUES ($1, $2, 'created', $3, $4, $5)`, workspaceID, id, userID, in.TargetCents, in.BudgetCents); err != nil {
			return domain.Target{}, fmt.Errorf("record target: %w", err)
		}
	case errors.Is(err, pgx.ErrNoRows):
		var status string
		if err := tx.QueryRow(ctx, `SELECT id, status FROM workspace_targets
			WHERE workspace_id = $1 AND measure = $2 AND period_start = $3 AND period_end = $4 FOR UPDATE`,
			workspaceID, in.Measure, in.PeriodStart, in.PeriodEnd).Scan(&id, &status); err != nil {
			return domain.Target{}, err
		}
		if status == domain.TargetApproved {
			return domain.Target{}, ErrTargetApproved
		}
		if _, err := tx.Exec(ctx, `UPDATE workspace_targets
			SET baseline_cents = $3, target_cents = $4, budget_cents = $5, owner_user_id = $6, updated_at = NOW()
			WHERE workspace_id = $1 AND id = $2 AND status = 'draft'`,
			workspaceID, id, in.BaselineCents, in.TargetCents, in.BudgetCents, in.OwnerUserID); err != nil {
			return domain.Target{}, fmt.Errorf("update draft target: %w", err)
		}
	default:
		return domain.Target{}, fmt.Errorf("save target: %w", err)
	}
	t, err := scanTarget(tx.QueryRow(ctx, `SELECT `+targetColumns+` `+targetFrom+` WHERE t.workspace_id = $1 AND t.id = $2`, workspaceID, id))
	if err != nil {
		return domain.Target{}, err
	}
	return t, tx.Commit(ctx)
}

// lockTarget reads a target of the workspace for update.
func lockTarget(ctx context.Context, tx pgx.Tx, workspaceID, id int) (status string, target int64, budget *int64, err error) {
	err = tx.QueryRow(ctx, `SELECT status, target_cents, budget_cents FROM workspace_targets
		WHERE workspace_id = $1 AND id = $2 FOR UPDATE`, workspaceID, id).Scan(&status, &target, &budget)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

func (r *targetRepository) Approve(ctx context.Context, workspaceID, userID, id int) error {
	tx, err := r.begin(ctx, workspaceID, userID)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	status, target, budget, err := lockTarget(ctx, tx, workspaceID, id)
	if err != nil {
		return err
	}
	if status == domain.TargetApproved {
		return tx.Commit(ctx) // already approved: nothing changes, nothing is logged again
	}
	if _, err := tx.Exec(ctx, `UPDATE workspace_targets SET status = 'approved', approved_by = $3, approved_at = NOW(), updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2`, workspaceID, id, userID); err != nil {
		return fmt.Errorf("approve target: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_target_changes
		(workspace_id, target_id, action, changed_by, new_target_cents, new_budget_cents)
		VALUES ($1, $2, 'approved', $3, $4, $5)`, workspaceID, id, userID, target, budget); err != nil {
		return fmt.Errorf("record approval: %w", err)
	}
	return tx.Commit(ctx)
}

func (r *targetRepository) Revise(ctx context.Context, workspaceID, userID, id int, targetCents int64, budgetCents *int64, reason string) error {
	tx, err := r.begin(ctx, workspaceID, userID)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	status, oldTarget, oldBudget, err := lockTarget(ctx, tx, workspaceID, id)
	if err != nil {
		return err
	}
	if status != domain.TargetApproved {
		return ErrTargetNotApproved
	}
	sameBudget := (oldBudget == nil && budgetCents == nil) || (oldBudget != nil && budgetCents != nil && *oldBudget == *budgetCents)
	if targetCents == oldTarget && sameBudget {
		return ErrTargetUnchanged
	}
	if _, err := tx.Exec(ctx, `UPDATE workspace_targets SET target_cents = $3, budget_cents = $4, updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2`, workspaceID, id, targetCents, budgetCents); err != nil {
		return fmt.Errorf("revise target: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_target_changes
		(workspace_id, target_id, action, changed_by, old_target_cents, new_target_cents, old_budget_cents, new_budget_cents, reason)
		VALUES ($1, $2, 'revised', $3, $4, $5, $6, $7, $8)`,
		workspaceID, id, userID, oldTarget, targetCents, oldBudget, budgetCents, reason); err != nil {
		return fmt.Errorf("record revision: %w", err)
	}
	return tx.Commit(ctx)
}

func (r *targetRepository) List(ctx context.Context, workspaceID int) ([]domain.Target, error) {
	rows, err := r.repos.DB.Query(ctx, `SELECT `+targetColumns+` `+targetFrom+`
		WHERE t.workspace_id = $1 ORDER BY t.period_end DESC, t.period_start DESC, t.id DESC LIMIT 200`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Target
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
