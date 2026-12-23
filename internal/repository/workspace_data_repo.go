package repository

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"aumkeeper/internal/config"
	"aumkeeper/internal/export"

	"github.com/jackc/pgx/v5"
)

// ExportWorkspace reads, for one workspace, every file in exportQueries
// that access allows.
func ExportWorkspace(ctx context.Context, r *Repositories, workspaceID int, access export.Access) ([]ExportTable, error) {
	// Read parent and child records from the same snapshot while staff keep working.
	tx, err := r.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("start workspace export: %w", err)
	}
	defer tx.Rollback(ctx)

	var out []ExportTable
	for _, q := range exportQueries {
		sql, header, ok := q.statement(access)
		if !ok {
			continue
		}
		rows, err := tx.Query(ctx, sql, workspaceID)
		if err != nil {
			return nil, fmt.Errorf("export %s: %w", q.name, err)
		}
		t := ExportTable{Name: q.name, Header: header}
		for rows.Next() {
			vals := make([]*string, len(header))
			ptrs := make([]any, len(header))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return nil, fmt.Errorf("export %s: %w", q.name, err)
			}
			row := make([]string, len(vals))
			for i, v := range vals {
				if v != nil {
					row[i] = *v
				}
			}
			t.Rows = append(t.Rows, row)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("export %s: %w", q.name, err)
		}
		out = append(out, t)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("finish workspace export: %w", err)
	}
	return out, nil
}

// ErrPlanActive: a business with a running paid plan can't be deleted
// until the plan is cancelled, so nobody is charged for a deleted
// business.
var ErrPlanActive = errors.New("cancel the paid plan before deleting the business")

// DeleteWorkspace removes a business and everything in it, in one
// transaction. People's sign-ins are kept (they may belong to other
// businesses); only their membership here goes. A row in
// workspace_deletions records that it happened and who did it, with none
// of the business's data.
func DeleteWorkspace(ctx context.Context, r *Repositories, workspaceID int, deletedBy string) error {
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	defer tx.Rollback(ctx)

	var status string
	// The plan's status as of now: an in-person plan whose paid days and
	// grace period are over has ended, even if its stored status still
	// says active (#542).
	err = tx.QueryRow(ctx, `SELECT COALESCE(`+effectiveStatus("s", "NOW()")+`, 'canceled')
		FROM workspaces w LEFT JOIN subscriptions s ON s.workspace_id = w.id
		WHERE w.id = $1 FOR UPDATE OF w`, workspaceID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	if status == "active" || status == "past_due" {
		return ErrPlanActive
	}

	// Posted journals are immutable except while their own business is
	// being deleted (migration 000042). SET LOCAL ends with the transaction.
	if _, err := tx.Exec(ctx, `SELECT set_config('aumkeeper.delete_workspace', $1, true)`, strconv.Itoa(workspaceID)); err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	// Tables that reference each other with RESTRICT or NO ACTION go first,
	// in this order; everything else cascades from the workspace.
	for _, q := range []string{
		`DELETE FROM invoices WHERE workspace_id = $1`,
		`DELETE FROM orders WHERE workspace_id = $1`,
		// Purchasing points at products, suppliers and order lines without a
		// cascade, so one purchase order used to block the delete (#1275).
		`DELETE FROM stock_receipts WHERE workspace_id = $1`,
		`DELETE FROM purchase_orders WHERE workspace_id = $1`,
		// Settlement records point at journals without a cascade (#546).
		`DELETE FROM bank_deposit_matches WHERE workspace_id = $1`,
		`DELETE FROM processor_settlements WHERE workspace_id = $1`,
		`DELETE FROM accounting_lines WHERE workspace_id = $1`,
		`DELETE FROM accounting_journals WHERE workspace_id = $1`,
		// Sessions pinned to this business end with it (sessions.workspace_id
		// cascades). Sign out its members' unpinned sessions too, so none of
		// them moves into another business they belong to (#547).
		`DELETE FROM sessions WHERE workspace_id IS NULL AND user_id IN (SELECT user_id FROM workspace_members WHERE workspace_id = $1)`,
		`DELETE FROM workspaces WHERE id = $1`,
	} {
		if _, err := tx.Exec(ctx, q, workspaceID); err != nil {
			return fmt.Errorf("delete workspace: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_deletions (workspace_id, deleted_by) VALUES ($1, $2)`,
		workspaceID, deletedBy); err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	return tx.Commit(ctx)
}

// WorkspaceDataStore exports and deletes whole businesses.
type WorkspaceDataStore struct{ repos *Repositories }

func NewWorkspaceDataStore(r *Repositories) *WorkspaceDataStore { return &WorkspaceDataStore{repos: r} }

func (s *WorkspaceDataStore) Export(ctx context.Context, workspaceID int, access export.Access) ([]ExportTable, error) {
	return ExportWorkspace(ctx, s.repos, workspaceID, access)
}

func (s *WorkspaceDataStore) Delete(ctx context.Context, workspaceID int, deletedBy string) error {
	return DeleteWorkspace(ctx, s.repos, workspaceID, deletedBy)
}

// SetTimeZone updates the business calendar for its current owner.
func (s *WorkspaceDataStore) SetTimeZone(ctx context.Context, workspaceID, userID int, name string) error {
	if name != "" {
		if _, err := config.ParseBusinessLocation(name); err != nil {
			return err
		}
	}
	tag, err := s.repos.DB.Exec(ctx, `
		UPDATE workspaces SET time_zone = $3 WHERE id = $1 AND EXISTS (
			SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 AND role = 'owner'
		)`, workspaceID, userID, name)
	if err != nil {
		return fmt.Errorf("update workspace time zone: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
