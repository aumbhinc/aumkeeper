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
	return exportFiles(ctx, r, workspaceID, "", access, sink)
}

// ExportWorkspaceList is ExportWorkspace for the one file called name. It
// returns ErrNotFound, with nothing sent, when there is no such file or
// access doesn't allow it.
func ExportWorkspaceList(ctx context.Context, r *Repositories, workspaceID int, name string, access export.Access, sink export.Sink) error {
	for _, q := range exportQueries {
		if q.name == name {
			if _, _, ok := q.statement(access); ok {
				return exportFiles(ctx, r, workspaceID, name, access, sink)
			}
		}
	}
	return ErrNotFound
}

// exportFiles sends every file, or only the one called only.
func exportFiles(ctx context.Context, r *Repositories, workspaceID int, only string, access export.Access, sink export.Sink) error {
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

	// A business that never made a tax category gets the files it always had.
	var categories bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tax_categories WHERE workspace_id = $1)`, workspaceID).Scan(&categories); err != nil {
		return fmt.Errorf("export tax categories: %w", err)
	}

	for _, q := range exportQueries {
		if q.name == "tax_categories" && !categories {
			continue
		}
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
		if categories {
			for _, column := range categoryColumns[q.name] {
				q = q.withExtra(column)
			}
		}
		sql, header, ok := q.statement(access)
		if !ok || only != "" && q.name != only {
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
	if err := deleteWorkspaceTx(ctx, tx, workspaceID, deletedBy); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// deleteWorkspaceTx removes a business inside tx, which must already hold
// the business row's lock and have done its own checks. It is shared by the
// owner's delete and the platform-admin removal (#1116) so both remove
// exactly the same things.
func deleteWorkspaceTx(ctx context.Context, tx pgx.Tx, workspaceID int, deletedBy string) error {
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
	return nil
}

// WorkspaceDataStore exports and deletes whole businesses.
type WorkspaceDataStore struct{ repos *Repositories }

func NewWorkspaceDataStore(r *Repositories) *WorkspaceDataStore { return &WorkspaceDataStore{repos: r} }

func (s *WorkspaceDataStore) Export(ctx context.Context, workspaceID int, access export.Access, sink export.Sink) error {
	return ExportWorkspace(ctx, s.repos, workspaceID, access, sink)
}

// ExportList sends one of the business's lists (see ExportWorkspaceList).
func (s *WorkspaceDataStore) ExportList(ctx context.Context, workspaceID int, name string, access export.Access, sink export.Sink) error {
	return ExportWorkspaceList(ctx, s.repos, workspaceID, name, access, sink)
}

// ListCounts is how many of each kind of record the business has, by the
// name its file has in the export. The built-in walk-in customer isn't
// someone the owner entered, so it isn't counted.
func (s *WorkspaceDataStore) ListCounts(ctx context.Context, workspaceID int) (map[string]int, error) {
	rows, err := s.repos.DB.Query(ctx, `
		SELECT 'products', count(*) FROM products WHERE workspace_id = $1
		UNION ALL SELECT 'customers', count(*) FROM customers WHERE workspace_id = $1 AND NOT is_walk_in
		UNION ALL SELECT 'staff', count(*) FROM staff WHERE workspace_id = $1
		UNION ALL SELECT 'tasks', count(*) FROM tasks WHERE workspace_id = $1
		UNION ALL SELECT 'orders', count(*) FROM orders WHERE workspace_id = $1
		UNION ALL SELECT 'stock_counts', count(*) FROM stock_counts WHERE workspace_id = $1
		UNION ALL SELECT 'shifts', count(*) FROM shifts WHERE workspace_id = $1
		UNION ALL SELECT 'suppliers', count(*) FROM suppliers WHERE workspace_id = $1
		UNION ALL SELECT 'income_and_expenses', count(*) FROM ledger_entries WHERE workspace_id = $1`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("count lists: %w", err)
	}
	counts := map[string]int{}
	var name string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&name, &n}, func() error {
		counts[name] = n
		return nil
	}); err != nil {
		return nil, fmt.Errorf("count lists: %w", err)
	}
	return counts, nil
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
