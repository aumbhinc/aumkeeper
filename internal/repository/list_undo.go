package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Undo of a list (#1716). Only a record nobody has touched is taken back:
// one that was changed since it was added, or that anything else points at,
// stays. Orders are cancelled the normal way, never deleted.

// ListImport is one list that was added.
type ListImport struct {
	ID        int64
	By        string
	CreatedAt time.Time
	UndoneAt  *time.Time
	Added     int
	Undone    int
	Left      int
}

// listTables is where each kind's records are, by the name of its page.
var listTables = map[string]string{
	"tasks": "tasks", "customers": "customers", "orders": "orders",
	"schedule": "shifts", "purchasing": "suppliers", "ledger": "ledger_entries",
}

// recordList remembers what a list added, in the transaction that added it.
// stamps are the records' versions when they were created, and nil when this
// transaction created them.
func recordList(ctx context.Context, tx pgx.Tx, workspaceID int, kind string, ids []int64, stamps []string, by domain.User) error {
	table, ok := listTables[kind]
	if !ok || len(ids) == 0 {
		return nil
	}
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO list_imports (workspace_id, kind, user_id, user_email) VALUES ($1, $2, $3, $4) RETURNING id`,
		workspaceID, kind, nullIfZero(by.ID), by.Email).Scan(&id); err != nil {
		return fmt.Errorf("record list: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO list_import_records (list_import_id, workspace_id, record_id, stamp)
		SELECT $1, $2, t.id, COALESCE(c.stamp, t.xmin::text)
		FROM `+table+` t LEFT JOIN unnest($3::bigint[], $4::text[]) AS c(id, stamp) ON c.id = t.id
		WHERE t.workspace_id = $2 AND t.id = ANY($3::bigint[])`, id, workspaceID, ids, stamps); err != nil {
		return fmt.Errorf("record list: %w", err)
	}
	return nil
}

// CreatedRecords notes the version each record had when it was created. A
// list whose records are saved one by one is remembered only at its end, and
// by then somebody may have changed the first ones: those must stay.
type CreatedRecords struct {
	mu     sync.Mutex
	stamps map[int64]string
}

type createdRecordsKey struct{}

// NoteCreated returns a context in which every supplier, expense and order
// that is created is noted. It is for one kind of record at a time.
func NoteCreated(ctx context.Context) (context.Context, *CreatedRecords) {
	c := &CreatedRecords{stamps: map[int64]string{}}
	return context.WithValue(ctx, createdRecordsKey{}, c), c
}

func noteCreated(ctx context.Context, id int64, stamp string) {
	if c, ok := ctx.Value(createdRecordsKey{}).(*CreatedRecords); ok {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.stamps[id] = stamp
	}
}

// noteCreatedIn is noteCreated for a record that tx created and has finished
// writing. table is never what a person typed.
func noteCreatedIn(ctx context.Context, tx pgx.Tx, table string, id int) error {
	if ctx.Value(createdRecordsKey{}) == nil {
		return nil
	}
	var stamp string
	if err := tx.QueryRow(ctx, `SELECT xmin::text FROM `+table+` WHERE id = $1`, id).Scan(&stamp); err != nil {
		return fmt.Errorf("note created: %w", err)
	}
	noteCreated(ctx, int64(id), stamp)
	return nil
}

// Record remembers a list whose records were each saved on their own, as
// they were when created. One that was not created, but found, is not part
// of it.
func (r *ListImportRepository) Record(ctx context.Context, workspaceID int, kind string, added []int64, created *CreatedRecords, by domain.User) error {
	var ids []int64
	var stamps []string
	created.mu.Lock()
	for _, id := range added {
		if stamp, ok := created.stamps[id]; ok {
			ids, stamps = append(ids, id), append(stamps, stamp)
		}
	}
	created.mu.Unlock()
	if len(ids) == 0 {
		return nil
	}
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := recordList(ctx, tx, workspaceID, kind, ids, stamps, by); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const listImportSelect = `
	SELECT l.id, l.user_email, l.created_at, l.undone_at, n.added, n.undone, n.kept
	FROM list_imports l CROSS JOIN LATERAL (
		SELECT count(*) AS added, count(*) FILTER (WHERE c.state = 'undone') AS undone, count(*) FILTER (WHERE c.state = 'left') AS kept
		FROM list_import_records c WHERE c.list_import_id = l.id) n
	WHERE l.workspace_id = $1 AND l.kind = $2 `

func scanListImport(row pgx.CollectableRow) (ListImport, error) {
	var l ListImport
	err := row.Scan(&l.ID, &l.By, &l.CreatedAt, &l.UndoneAt, &l.Added, &l.Undone, &l.Left)
	return l, err
}

// RecentLists returns the lists of one kind added since a time, newest first.
func (r *ListImportRepository) RecentLists(ctx context.Context, workspaceID int, kind string, since time.Time, limit int) ([]ListImport, error) {
	rows, err := r.repos.DB.Query(ctx, listImportSelect+`AND l.created_at >= $3 ORDER BY l.id DESC LIMIT $4`, workspaceID, kind, since, limit)
	if err != nil {
		return nil, fmt.Errorf("recent lists: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanListImport)
	if err != nil {
		return nil, fmt.Errorf("recent lists: %w", err)
	}
	return out, nil
}

// UndoList takes back what a list added, except records that were changed or
// used since. Undoing again changes nothing. Owners and admins only.
func (r *ListImportRepository) UndoList(ctx context.Context, workspaceID int, kind string, id int64, by domain.User) error {
	table, ok := listTables[kind]
	if !ok {
		return ErrNotFound
	}
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := requireManager(ctx, tx, workspaceID, by.ID); err != nil {
		return err
	}
	// Before any order or product, in the order every sale and refund uses.
	if err := shareWorkspace(ctx, tx, workspaceID); err != nil {
		return err
	}
	// The row lock makes a second tap wait, and then find the work done.
	var undone bool
	err = tx.QueryRow(ctx, `SELECT undone_at IS NOT NULL FROM list_imports WHERE workspace_id = $1 AND kind = $2 AND id = $3 FOR UPDATE`,
		workspaceID, kind, id).Scan(&undone)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock list: %w", err)
	}
	if undone {
		return nil
	}
	// Locked in one order. While they are, nothing new can point at them.
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM `+table+` t WHERE t.workspace_id = $1 AND t.id IN (
			SELECT record_id FROM list_import_records WHERE workspace_id = $1 AND list_import_id = $2)
		ORDER BY t.id FOR UPDATE`, workspaceID, id); err != nil {
		return fmt.Errorf("lock records: %w", err)
	}
	var ids []int64
	if kind == "orders" {
		ids, err = undoOrders(ctx, tx, workspaceID, id)
	} else {
		ids, err = undoRecords(ctx, tx, workspaceID, table, id)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE list_import_records SET state = CASE WHEN record_id = ANY($2::bigint[]) THEN 'undone' ELSE 'left' END
		WHERE list_import_id = $1`, id, ids); err != nil {
		return fmt.Errorf("mark records: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE list_imports SET undone_at = NOW(), undone_by_email = $3 WHERE workspace_id = $1 AND id = $2`,
		workspaceID, id, by.Email); err != nil {
		return fmt.Errorf("finish undo: %w", err)
	}
	return tx.Commit(ctx)
}

// undoRecords deletes the list's untouched records and returns their ids.
func undoRecords(ctx context.Context, tx pgx.Tx, workspaceID int, table string, id int64) ([]int64, error) {
	// Whatever points at this table, today or after a later migration, keeps
	// a record. Read from the schema, so a new table can't be forgotten.
	rows, err := tx.Query(ctx, `
		SELECT format('NOT EXISTS (SELECT 1 FROM %s x WHERE x.%I = t.id)', c.conrelid::regclass, a.attname)
		FROM pg_constraint c
		CROSS JOIN LATERAL unnest(c.conkey, c.confkey) AS k(col, ref)
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.col
		JOIN pg_attribute f ON f.attrelid = c.confrelid AND f.attnum = k.ref
		WHERE c.contype = 'f' AND c.confrelid = $1::text::regclass AND f.attname = 'id'
		ORDER BY 1`, table)
	if err != nil {
		return nil, fmt.Errorf("read references: %w", err)
	}
	unused, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read references: %w", err)
	}
	where, args := strings.Join(append([]string{"TRUE"}, unused...), " AND "), []any{workspaceID, id}
	if table == "ledger_entries" {
		closed, err := closedListDays(ctx, tx, workspaceID, id)
		if err != nil {
			return nil, err
		}
		where, args = where+" AND t.entry_date <> ALL($3::date[])", append(args, closed)
	}
	rows, err = tx.Query(ctx, `
		DELETE FROM `+table+` t USING list_import_records c
		WHERE c.workspace_id = $1 AND c.list_import_id = $2
		  AND t.workspace_id = $1 AND t.id = c.record_id AND t.xmin::text = c.stamp AND `+where+`
		RETURNING t.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("undo list: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("undo list: %w", err)
	}
	return ids, nil
}

// closedListDays are the days of a list's expenses that are in closed books.
// It holds the lock that closing the books waits for.
func closedListDays(ctx context.Context, tx pgx.Tx, workspaceID int, id int64) ([]time.Time, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT t.entry_date FROM ledger_entries t JOIN list_import_records c ON c.record_id = t.id
		WHERE c.workspace_id = $1 AND c.list_import_id = $2 AND t.workspace_id = $1`, workspaceID, id)
	if err != nil {
		return nil, fmt.Errorf("expense days: %w", err)
	}
	days, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return nil, fmt.Errorf("expense days: %w", err)
	}
	closed := []time.Time{}
	for _, d := range days {
		err := accounting.CheckPeriod(ctx, tx, int64(workspaceID), d)
		if errors.Is(err, accounting.ErrPeriodClosed) {
			closed = append(closed, d)
		} else if err != nil {
			return nil, err
		}
	}
	return closed, nil
}

// undoOrders cancels the list's orders that are still open, unchanged and not
// invoiced: their items go back in stock. Their one-time key is dropped, so
// the corrected list can be added.
func undoOrders(ctx context.Context, tx pgx.Tx, workspaceID int, id int64) ([]int64, error) {
	rows, err := tx.Query(ctx, `
		SELECT t.id FROM orders t JOIN list_import_records c ON c.record_id = t.id
		WHERE c.workspace_id = $1 AND c.list_import_id = $2 AND t.workspace_id = $1 AND t.xmin::text = c.stamp
		  AND t.status = $3 AND NOT EXISTS (SELECT 1 FROM invoices i WHERE i.order_id = t.id)
		ORDER BY t.id`, workspaceID, id, domain.OrderStatusOpen)
	if err != nil {
		return nil, fmt.Errorf("undo orders: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("undo orders: %w", err)
	}
	for _, order := range ids {
		if err := cancelOrderTx(ctx, tx, workspaceID, int(order)); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `UPDATE orders SET status = $2, client_token = '', updated_at = NOW() WHERE id = $1`,
			order, domain.OrderStatusCancelled); err != nil {
			return nil, fmt.Errorf("cancel order: %w", err)
		}
	}
	return ids, nil
}
