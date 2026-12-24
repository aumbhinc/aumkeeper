package repository

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// ErrImportBusy: the business already has an import being worked on.
	ErrImportBusy = errors.New("another import is in progress")
	// ErrImportChanged: the import is no longer in the state the page
	// showed.
	ErrImportChanged = errors.New("the import has changed")
	// ErrImportLeaseLost: another machine has taken the import over.
	ErrImportLeaseLost = errors.New("import taken over by another worker")
)

// importLease is how long a worker may go without saving progress before
// another takes the import over.
const importLease = "2 minutes"

// maxImportDrafts is how many unapproved uploads a business keeps.
const maxImportDrafts = 3

// ProductImportRepository stores product imports (#627). Every method that
// serves a page takes the signed-in workspace and finds only its imports.
type ProductImportRepository struct{ repos *Repositories }

func NewProductImportRepository(r *Repositories) *ProductImportRepository {
	return &ProductImportRepository{repos: r}
}

const importColumns = `id, workspace_id, COALESCE(user_id, 0), user_email, file_name, status, mapping, revision,
	total_rows, created, skipped, failed, removed, updated, restored, attempts, lease_token, created_at, finished_at`

func importDest(i *domain.ProductImport) []any {
	return []any{&i.ID, &i.WorkspaceID, &i.User.ID, &i.User.Email, &i.FileName, &i.Status, &i.Mapping, &i.Revision,
		&i.Total, &i.Created, &i.Skipped, &i.Failed, &i.Removed, &i.Updated, &i.Restored, &i.Attempts, &i.LeaseToken, &i.CreatedAt, &i.FinishedAt}
}

// Add stores an uploaded file as a draft and drops the business's oldest
// drafts past the limit.
func (r *ProductImportRepository) Add(ctx context.Context, i domain.ProductImport) (int64, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	var id int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO product_imports (workspace_id, user_id, user_email, file_name, file)
		VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		i.WorkspaceID, nullIfZero(i.User.ID), i.User.Email, i.FileName, i.File).Scan(&id); err != nil {
		return 0, fmt.Errorf("add import: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM product_imports WHERE workspace_id = $1 AND status = 'draft' AND id NOT IN (
			SELECT id FROM product_imports WHERE workspace_id = $1 AND status = 'draft' ORDER BY id DESC LIMIT $2)`,
		i.WorkspaceID, maxImportDrafts); err != nil {
		return 0, fmt.Errorf("drop old drafts: %w", err)
	}
	return id, tx.Commit(ctx)
}

// Get returns one import, or ErrNotFound. Only a draft comes with its stored
// file: the progress page asks every few seconds.
func (r *ProductImportRepository) Get(ctx context.Context, workspaceID int, id int64) (domain.ProductImport, error) {
	var i domain.ProductImport
	err := r.repos.DB.QueryRow(ctx, `SELECT `+importColumns+`, CASE WHEN status = 'draft' THEN file END FROM product_imports WHERE workspace_id = $1 AND id = $2`,
		workspaceID, id).Scan(append(importDest(&i), &i.File)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return i, ErrNotFound
	}
	if err != nil {
		return i, fmt.Errorf("get import: %w", err)
	}
	return i, nil
}

// Recent lists a business's latest imports, without their files.
func (r *ProductImportRepository) Recent(ctx context.Context, workspaceID, limit int) ([]domain.ProductImport, error) {
	rows, err := r.repos.DB.Query(ctx, `SELECT `+importColumns+` FROM product_imports WHERE workspace_id = $1 ORDER BY id DESC LIMIT $2`, workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("list imports: %w", err)
	}
	defer rows.Close()
	var out []domain.ProductImport
	for rows.Next() {
		var i domain.ProductImport
		if err := rows.Scan(importDest(&i)...); err != nil {
			return nil, fmt.Errorf("scan import: %w", err)
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// Currency is the business's currency code.
func (r *ProductImportRepository) Currency(ctx context.Context, workspaceID int) (string, error) {
	var code string
	if err := r.repos.DB.QueryRow(ctx, `SELECT currency FROM workspaces WHERE id = $1`, workspaceID).Scan(&code); err != nil {
		return "", fmt.Errorf("read currency: %w", err)
	}
	return code, nil
}

// SetMapping saves how a draft's columns are read. ErrImportChanged when it
// is no longer a draft.
func (r *ProductImportRepository) SetMapping(ctx context.Context, workspaceID int, id int64, mapping []byte) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE product_imports SET mapping = $3, revision = revision + 1
		WHERE workspace_id = $1 AND id = $2 AND status = 'draft'`, workspaceID, id, mapping)
	return changedOne(tag, err)
}

// Start approves a draft for adding, as it was shown at revision, or lets a
// stopped import continue.
// basis is the changes to existing products that were approved with a draft.
func (r *ProductImportRepository) Start(ctx context.Context, workspaceID int, id int64, revision int, basis []byte) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE product_imports SET status = 'queued', started_at = COALESCE(started_at, NOW()), attempts = 0, lease_token = '', lease_until = NULL,
			basis = COALESCE($4, basis)
		WHERE workspace_id = $1 AND id = $2 AND revision = $3 AND status IN ('draft', 'failed') AND file IS NOT NULL`, workspaceID, id, revision, basis)
	return changedOne(tag, err)
}

// Undo asks for a finished import's products to be taken out again.
func (r *ProductImportRepository) Undo(ctx context.Context, workspaceID int, id int64) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE product_imports SET status = 'undoing', attempts = 0, lease_token = '', lease_until = NULL
		WHERE workspace_id = $1 AND id = $2 AND status IN ('done', 'failed')`, workspaceID, id)
	return changedOne(tag, err)
}

func changedOne(tag pgconn.CommandTag, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "product_imports_active" {
		return ErrImportBusy
	}
	if err != nil {
		return fmt.Errorf("change import: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrImportChanged
	}
	return nil
}

// Rows lists an import's rows with one of the outcomes, in file order.
func (r *ProductImportRepository) Rows(ctx context.Context, workspaceID int, id int64, limit int, outcomes ...string) ([]domain.ProductImportRow, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT position, line, name, sku, outcome, reason, COALESCE(product_id, 0) FROM product_import_rows
		WHERE workspace_id = $1 AND import_id = $2 AND outcome = ANY($3) ORDER BY position LIMIT $4`, workspaceID, id, outcomes, limit)
	if err != nil {
		return nil, fmt.Errorf("list import rows: %w", err)
	}
	defer rows.Close()
	var out []domain.ProductImportRow
	for rows.Next() {
		var x domain.ProductImportRow
		if err := rows.Scan(&x.Position, &x.Line, &x.Name, &x.SKU, &x.Outcome, &x.Reason, &x.ProductID); err != nil {
			return nil, fmt.Errorf("scan import row: %w", err)
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// GiveUp stops imports whose workers ended max times in a row without
// saving any progress or saying why, as when a file crashes the app. An undo
// goes back to finished, so it can be asked for again.
func (r *ProductImportRepository) GiveUp(ctx context.Context, max int) (int64, error) {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE product_imports SET status = CASE status WHEN 'undoing' THEN 'done' ELSE 'failed' END,
			lease_token = '', lease_until = NULL, finished_at = NOW()
		WHERE status IN ('running', 'undoing') AND attempts >= $1 AND lease_until < NOW()`, max)
	if err != nil {
		return 0, fmt.Errorf("give up imports: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Claim gives this worker an import to work on: one that is waiting, or one
// whose worker stopped. The one that has waited longest comes first, whether
// it is new, gave up its turn or lost its machine, so none waits forever
// behind others that keep taking turns. ErrNotFound when there is none.
func (r *ProductImportRepository) Claim(ctx context.Context, token string) (domain.ProductImport, error) {
	var i domain.ProductImport
	err := r.repos.DB.QueryRow(ctx, `
		UPDATE product_imports SET status = CASE status WHEN 'queued' THEN 'running' ELSE status END,
			attempts = attempts + 1, lease_token = $1, lease_until = NOW() + interval '`+importLease+`'
		WHERE id = (
			SELECT id FROM product_imports
			WHERE status IN ('queued', 'running', 'undoing') AND (lease_until IS NULL OR lease_until < NOW())
			ORDER BY COALESCE(lease_until, started_at) NULLS LAST, id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING `+importColumns+`, file, basis`, token).Scan(append(importDest(&i), &i.File, &i.Basis)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return i, ErrNotFound
	}
	if err != nil {
		return i, fmt.Errorf("claim import: %w", err)
	}
	return i, nil
}

// SetTotal records how many rows the import has, for its progress.
func (r *ProductImportRepository) SetTotal(ctx context.Context, i domain.ProductImport, total int) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE product_imports SET total_rows = $3, lease_until = NOW() + interval '`+importLease+`'
		WHERE id = $1 AND lease_token = $2`, i.ID, i.LeaseToken, total)
	if err != nil {
		return fmt.Errorf("save import total: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrImportLeaseLost
	}
	return nil
}

// SaveRows records what happened to a batch of rows and extends the lease.
// Progress resets the count of failed attempts.
func (r *ProductImportRepository) SaveRows(ctx context.Context, i domain.ProductImport, rows []domain.ProductImportRow) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := saveProgress(ctx, tx, i, rows); err != nil {
		return err
	}
	if err := saveRows(ctx, tx, i, rows, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// saveProgress counts rows in the import's progress. ErrImportLeaseLost
// when another machine has taken over. It locks the import until tx ends.
func saveProgress(ctx context.Context, tx pgx.Tx, i domain.ProductImport, rows []domain.ProductImportRow) error {
	n := map[string]int{}
	for _, x := range rows {
		n[x.Outcome]++
	}
	tag, err := tx.Exec(ctx, `
		UPDATE product_imports SET created = created + $3, skipped = skipped + $4, failed = failed + $5, updated = updated + $6,
			attempts = 1, lease_until = NOW() + interval '`+importLease+`'
		WHERE id = $1 AND lease_token = $2 AND status = 'running'`,
		i.ID, i.LeaseToken, n[domain.ImportRowCreated], n[domain.ImportRowSkipped], n[domain.ImportRowFailed], n[domain.ImportRowUpdated])
	if err != nil {
		return fmt.Errorf("save import progress: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrImportLeaseLost
	}
	return nil
}

// saveRows records rows; changes are those of updated ones, by position.
func saveRows(ctx context.Context, tx pgx.Tx, i domain.ProductImport, rows []domain.ProductImportRow, changes map[int]domain.ImportChange) error {
	return copyRows(ctx, tx, "product_import_rows",
		[]string{"workspace_id", "import_id", "position", "line", "name", "sku", "outcome", "reason", "product_id", "change"}, len(rows), func(k int) []any {
			x := rows[k]
			var change any
			if c, ok := changes[x.Position]; ok && x.Outcome == domain.ImportRowUpdated {
				change = c
			}
			return []any{i.WorkspaceID, i.ID, x.Position, x.Line, x.Name, x.SKU, x.Outcome, x.Reason, nullIfZero(x.ProductID), change}
		})
}

func copyRows(ctx context.Context, tx pgx.Tx, table string, columns []string, n int, row func(int) []any) error {
	if n == 0 {
		return nil
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{table}, columns, pgx.CopyFromSlice(n, func(k int) ([]any, error) { return row(k), nil })); err != nil {
		return fmt.Errorf("save %s: %w", table, err)
	}
	return nil
}

// DonePositions are the rows already recorded for an import.
func (r *ProductImportRepository) DonePositions(ctx context.Context, i domain.ProductImport) (map[int]bool, error) {
	rows, err := r.repos.DB.Query(ctx, `SELECT position FROM product_import_rows WHERE import_id = $1`, i.ID)
	if err != nil {
		return nil, fmt.Errorf("read import rows: %w", err)
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return nil, fmt.Errorf("scan import row: %w", err)
		}
		out[n] = true
	}
	return out, rows.Err()
}

// Finish ends this worker's turn with status. The stored file is dropped
// unless the import can still be continued.
func (r *ProductImportRepository) Finish(ctx context.Context, i domain.ProductImport, status string) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE product_imports SET status = $3, lease_token = '', lease_until = NULL, finished_at = NOW(),
			file = CASE WHEN $3 = 'failed' THEN file END, basis = CASE WHEN $3 = 'failed' THEN basis END
		WHERE id = $1 AND lease_token = $2`, i.ID, i.LeaseToken, status)
	if err != nil {
		return fmt.Errorf("finish import: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrImportLeaseLost
	}
	return nil
}

// OthersWaiting reports whether another import could be worked on now.
func (r *ProductImportRepository) OthersWaiting(ctx context.Context, i domain.ProductImport) (bool, error) {
	var waiting bool
	if err := r.repos.DB.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM product_imports
			WHERE status IN ('queued', 'running', 'undoing') AND (lease_until IS NULL OR lease_until < NOW()) AND id <> $1)`, i.ID).Scan(&waiting); err != nil {
		return false, fmt.Errorf("look for waiting imports: %w", err)
	}
	return waiting, nil
}

// Yield ends the turn of an import that got on well, so that another gets
// one. It waits a second itself, behind those that are waiting now.
func (r *ProductImportRepository) Yield(ctx context.Context, i domain.ProductImport) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE product_imports SET attempts = 0, lease_token = '', lease_until = NOW() + interval '1 second'
		WHERE id = $1 AND lease_token = $2`, i.ID, i.LeaseToken)
	if err != nil {
		return fmt.Errorf("yield import: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrImportLeaseLost
	}
	return nil
}

// Release lets the import be picked up again after wait.
func (r *ProductImportRepository) Release(ctx context.Context, i domain.ProductImport, wait time.Duration) error {
	_, err := r.repos.DB.Exec(ctx, `
		UPDATE product_imports SET lease_token = '', lease_until = NOW() + $3::bigint * interval '1 millisecond'
		WHERE id = $1 AND lease_token = $2`, i.ID, i.LeaseToken, wait.Milliseconds())
	return err
}

// untouched is true for a product p that is as it was when it was created:
// every edit and stock change moves updated_at, and nothing refers to it.
const untouched = `(p.updated_at = p.created_at AND NOT p.online_published
	AND NOT EXISTS (SELECT 1 FROM order_items o WHERE o.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM purchase_order_lines l WHERE l.workspace_id = p.workspace_id AND l.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM stock_receipts s WHERE s.workspace_id = p.workspace_id AND s.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM stock_count_lines c WHERE c.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM location_stock b WHERE b.workspace_id = p.workspace_id AND b.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM product_images g WHERE g.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM product_packs k WHERE k.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM service_inquiries q WHERE q.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM stock_movements m WHERE m.product_id = p.id AND m.reason <> 'opening'))`

// ImportKeyPrefix starts the one-time key of every product of an import.
func ImportKeyPrefix(id int64) string { return fmt.Sprintf("import-%d-", id) }

// importKeys are the one-time keys of an import's rows from up to to.
func importKeys(id int64, from, to int) []string {
	keys := make([]string, 0, to-from)
	for n := from; n < to; n++ {
		keys = append(keys, ImportKeyPrefix(id)+strconv.Itoa(n))
	}
	return keys
}

// UndoBatch deletes those products that the import added for its rows from
// up to to and nobody has used or changed since. A product that was sold,
// ordered, counted, edited, put online or given a picture stays. Products
// are found by their one-time key, so one saved just before a crash, with no
// row recorded, is not missed.
func (r *ProductImportRepository) UndoBatch(ctx context.Context, i domain.ProductImport, from, to int) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := shareWorkspace(ctx, tx, i.WorkspaceID); err != nil {
		return err
	}
	// Lock the products, then check them again: a sale or edit at the same
	// moment either waits and finds no product, or is seen by the delete.
	rows, err := tx.Query(ctx, `
		SELECT p.id FROM products p
		WHERE p.workspace_id = $1 AND p.request_key = ANY($2) AND `+untouched+`
		ORDER BY p.id FOR UPDATE`, i.WorkspaceID, importKeys(i.ID, from, to))
	if err != nil {
		return fmt.Errorf("lock imported products: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return fmt.Errorf("lock imported products: %w", err)
	}
	n := 0
	if len(ids) > 0 {
		tag, err := tx.Exec(ctx, `DELETE FROM products p WHERE p.workspace_id = $1 AND p.id = ANY($2) AND `+untouched, i.WorkspaceID, ids)
		if err != nil {
			return fmt.Errorf("undo import: %w", err)
		}
		n = int(tag.RowsAffected())
	}
	tag, err := tx.Exec(ctx, `
		UPDATE product_imports SET removed = removed + $3, created = GREATEST(created, removed + $3),
			attempts = 1, lease_until = NOW() + interval '`+importLease+`'
		WHERE id = $1 AND lease_token = $2 AND status = 'undoing'`, i.ID, i.LeaseToken, n)
	if err != nil {
		return fmt.Errorf("save undo progress: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrImportLeaseLost
	}
	return tx.Commit(ctx)
}

// CountCreated corrects how many products an import that was undone had
// added, for one that was saved just before a crash and never counted.
func (r *ProductImportRepository) CountCreated(ctx context.Context, i domain.ProductImport) error {
	if _, err := r.repos.DB.Exec(ctx, `
		UPDATE product_imports SET created = removed + (SELECT count(*) FROM products p WHERE p.workspace_id = $3 AND starts_with(p.request_key, $4))
		WHERE id = $1 AND lease_token = $2 AND status = 'undoing'`, i.ID, i.LeaseToken, i.WorkspaceID, ImportKeyPrefix(i.ID)); err != nil {
		return fmt.Errorf("count imported products: %w", err)
	}
	return nil
}

// DropOldDrafts deletes uploads nobody approved within a week.
func (r *ProductImportRepository) DropOldDrafts(ctx context.Context) error {
	_, err := r.repos.DB.Exec(ctx, `DELETE FROM product_imports WHERE status = 'draft' AND created_at < NOW() - interval '7 days'`)
	return err
}
