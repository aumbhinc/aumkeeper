package repository

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/export"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrExportRunning: this business already has an export running, on this
// machine or another.
var ErrExportRunning = errors.New("an export of this business is already running")

// ExportTimeLimit is the longest one export may take, reader included. The
// snapshot holds a database connection until the last row is sent.
const ExportTimeLimit = 5 * time.Minute

// ExportWorkspace sends, for one workspace, every file in exportQueries that
// access allows to sink, row by row as they come from the database, so
// memory use doesn't grow with the business. After an error the sink has
// only part of the records.
func ExportWorkspace(ctx context.Context, r *Repositories, workspaceID int, access export.Access, sink export.Sink) error {
	ctx, cancel := context.WithTimeout(ctx, ExportTimeLimit)
	defer cancel()
	// Read parent and child records from the same snapshot while staff keep working.
	tx, err := r.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("start workspace export: %w", err)
	}
	defer tx.Rollback(ctx)

	// Rows are read only as fast as the person's connection takes them, so
	// the pool's ordinary limits (db.PoolConfig) would cut a slow download
	// off. ExportTimeLimit replaces them, for this transaction only.
	limit := strconv.FormatInt(ExportTimeLimit.Milliseconds(), 10)
	if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true), set_config('idle_in_transaction_session_timeout', $1, true)`, limit); err != nil {
		return fmt.Errorf("start workspace export: %w", err)
	}
	// One export per business at a time, across machines. The lock ends with
	// the transaction.
	var free bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('workspace_export:' || $1::bigint::text, 0))`,
		workspaceID).Scan(&free); err != nil {
		return fmt.Errorf("start workspace export: %w", err)
	}
	if !free {
		return ErrExportRunning
	}

	for _, q := range exportQueries {
		// Asked before the file starts, since the header can't change once
		// rows are sent. The snapshot makes the answer hold for the rows.
		for _, extra := range exportExtras[q.name] {
			var used bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 "+q.from+" AND "+extra.column+"::text <> $2)",
				workspaceID, extra.usual).Scan(&used); err != nil {
				return fmt.Errorf("export %s: %w", q.name, err)
			}
			if used {
				q = q.withExtra(extra.column)
			}
		}
		sql, header, ok := q.statement(access)
		if !ok {
			continue
		}
		if err := sink.File(q.name, header); err != nil {
			return fmt.Errorf("export %s: %w", q.name, err)
		}
		rows, err := tx.Query(ctx, sql, workspaceID)
		if err != nil {
			return fmt.Errorf("export %s: %w", q.name, err)
		}
		if err := sendRows(rows, len(header), sink); err != nil {
			cancel() // or closing would first read every row that's left
			rows.Close()
			return fmt.Errorf("export %s: %w", q.name, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("finish workspace export: %w", err)
	}
	return nil
}

// sendRows passes each row to sink as text, with NULL as an empty cell.
func sendRows(rows pgx.Rows, columns int, sink export.Sink) error {
	vals := make([]*string, columns)
	ptrs := make([]any, columns)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	cells := make([]string, columns)
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		for i, v := range vals {
			cells[i] = ""
			if v != nil {
				cells[i] = *v
			}
		}
		if err := sink.Row(cells); err != nil {
			return err
		}
	}
	return rows.Err()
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

func (s *WorkspaceDataStore) Export(ctx context.Context, workspaceID int, access export.Access, sink export.Sink) error {
	return ExportWorkspace(ctx, s.repos, workspaceID, access, sink)
}

func (s *WorkspaceDataStore) Delete(ctx context.Context, workspaceID int, deletedBy string) error {
	return DeleteWorkspace(ctx, s.repos, workspaceID, deletedBy)
}

// ErrCurrencyFixed means the business holds amounts, so its currency can't
// change (#1333).
var ErrCurrencyFixed = errors.New("the business has amounts in its currency")

// HasAmounts reports whether the business has any priced or financial record.
func (s *WorkspaceDataStore) HasAmounts(ctx context.Context, workspaceID int) (bool, error) {
	var has bool
	if err := s.repos.DB.QueryRow(ctx, `SELECT workspace_has_amounts($1)`, workspaceID).Scan(&has); err != nil {
		return false, fmt.Errorf("check workspace amounts: %w", err)
	}
	return has, nil
}

// SetCountry moves a business to another country, for its current owner. The
// currency follows the country, and the database refuses the whole change
// (ErrCurrencyFixed) once the business holds amounts. The state and what was
// said about tax belong to the old country, so they are cleared, never
// carried over; the time zone changes only when the new country has just one.
func (s *WorkspaceDataStore) SetCountry(ctx context.Context, workspaceID, userID int, code string) error {
	country, ok := currency.LookupCountry(code)
	if !ok {
		return fmt.Errorf("set workspace country: unknown country %q", code)
	}
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// The lock the currency trigger takes, taken first: taking a weaker one
	// now and that one later could deadlock with a record being saved.
	var from string
	if err := tx.QueryRow(ctx, `SELECT country FROM workspaces WHERE id = $1 FOR UPDATE`, workspaceID).Scan(&from); errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return fmt.Errorf("lock workspace: %w", err)
	}
	if _, _, err := financeActor(ctx, tx, workspaceID, userID, true); err != nil {
		return err
	}
	if from == country.Code {
		return nil // the same change sent twice
	}
	_, err = tx.Exec(ctx, `
		UPDATE workspaces SET country = $2, currency = $3, state = '',
			time_zone = CASE WHEN $4::text = '' THEN time_zone ELSE $4::text END, updated_at = NOW()
		WHERE id = $1`, workspaceID, country.Code, country.Currency, currency.LocalFor(country.Code).TimeZone)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.ConstraintName == "workspaces_currency_locked" {
		return ErrCurrencyFixed
	}
	if err != nil {
		return fmt.Errorf("set workspace country: %w", err)
	}
	if err := leaveCountryTax(ctx, tx, workspaceID, userID, from, country.Code); err != nil {
		return err
	}
	return tx.Commit(ctx)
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
