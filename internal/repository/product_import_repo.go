package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
	total_rows, created, skipped, failed, removed, updated, restored, attempts, lease_token, created_at, finished_at, kind, note`

func importDest(i *domain.ProductImport) []any {
	return []any{&i.ID, &i.WorkspaceID, &i.User.ID, &i.User.Email, &i.FileName, &i.Status, &i.Mapping, &i.Revision,
		&i.Total, &i.Created, &i.Skipped, &i.Failed, &i.Removed, &i.Updated, &i.Restored, &i.Attempts, &i.LeaseToken, &i.CreatedAt, &i.FinishedAt, &i.Kind, &i.Note}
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
	if err := dropExtraDrafts(ctx, tx, i.WorkspaceID); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

func dropExtraDrafts(ctx context.Context, tx pgx.Tx, workspaceID int) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM product_imports WHERE workspace_id = $1 AND status = 'draft' AND id NOT IN (
			SELECT id FROM product_imports WHERE workspace_id = $1 AND status = 'draft' ORDER BY id DESC LIMIT $2)`,
		workspaceID, maxImportDrafts); err != nil {
		return fmt.Errorf("drop old drafts: %w", err)
	}
	return nil
}

// menuReadLimit is how long a menu may take to read. Past it the machine
// that was reading it has stopped.
const menuReadLimit = "3 minutes"

// AddReading records that a menu is being read, or returns ErrImportBusy
// when the business already has one being read.
func (r *ProductImportRepository) AddReading(ctx context.Context, i domain.ProductImport) (int64, error) {
	if err := r.endStaleReading(ctx, i.WorkspaceID); err != nil {
		return 0, err
	}
	var id int64
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO product_imports (workspace_id, user_id, user_email, file_name, kind, status, wording_allowed)
		VALUES ($1, $2, $3, $4, 'menu', 'reading', $5) RETURNING id`,
		i.WorkspaceID, nullIfZero(i.User.ID), i.User.Email, i.FileName, i.WordingAllowed).Scan(&id)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "product_imports_reading" {
		return 0, ErrImportBusy
	}
	if err != nil {
		return 0, fmt.Errorf("add menu: %w", err)
	}
	return id, nil
}

func (r *ProductImportRepository) endStaleReading(ctx context.Context, workspaceID int) error {
	if _, err := r.repos.DB.Exec(ctx, `
		UPDATE product_imports SET status = 'unread', finished_at = NOW(), note = 'Reading this menu stopped partway. Nothing was added. Try again.'
		WHERE workspace_id = $1 AND status = 'reading' AND created_at < NOW() - interval '`+menuReadLimit+`'`, workspaceID); err != nil {
		return fmt.Errorf("end stale menu: %w", err)
	}
	return nil
}

// SaveReading turns a menu that was read into a draft for the owner to check.
func (r *ProductImportRepository) SaveReading(ctx context.Context, workspaceID int, id int64, file []byte, note string) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := changedOne(tx.Exec(ctx, `
		UPDATE product_imports SET status = 'draft', file = $3, note = $4
		WHERE workspace_id = $1 AND id = $2 AND status = 'reading'`, workspaceID, id, file, note)); err != nil {
		return err
	}
	if err := dropExtraDrafts(ctx, tx, workspaceID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// FailReading records why a menu couldn't be read.
func (r *ProductImportRepository) FailReading(ctx context.Context, workspaceID int, id int64, why string) error {
	return changedOne(r.repos.DB.Exec(ctx, `
		UPDATE product_imports SET status = 'unread', note = $3, finished_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND status = 'reading'`, workspaceID, id, why))
}

// SetFile replaces the rows of a menu's draft with the owner's corrections
// to what the page showed at revision, and returns the new revision.
func (r *ProductImportRepository) SetFile(ctx context.Context, workspaceID int, id int64, revision int, file []byte) (int, error) {
	err := r.repos.DB.QueryRow(ctx, `
		UPDATE product_imports SET file = $4, revision = revision + 1
		WHERE workspace_id = $1 AND id = $2 AND revision = $3 AND status = 'draft' AND kind = 'menu'
		RETURNING revision`, workspaceID, id, revision, file).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrImportChanged
	}
	if err != nil {
		return 0, fmt.Errorf("save menu: %w", err)
	}
	return revision, nil
}

// Get returns one import, or ErrNotFound. Only a draft comes with its stored
// file: the progress page asks every few seconds.
func (r *ProductImportRepository) Get(ctx context.Context, workspaceID int, id int64) (domain.ProductImport, error) {
	var i domain.ProductImport
	if err := r.endStaleReading(ctx, workspaceID); err != nil {
		return i, err
	}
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

// ForSale is how many of the products an import added can be sold now.
func (r *ProductImportRepository) ForSale(ctx context.Context, workspaceID int, id int64) (n int, err error) {
	err = r.repos.DB.QueryRow(ctx, `SELECT count(*) FROM product_import_rows x JOIN products p ON p.id = x.product_id AND p.workspace_id = x.workspace_id
		WHERE x.workspace_id = $1 AND x.import_id = $2 AND x.outcome = $3 AND p.status = $4`, workspaceID, id, domain.ImportRowCreated, domain.ProductStatusActive).Scan(&n)
	return n, err
}

// SetMapping saves how a draft's columns are read. ErrImportChanged when it
// is no longer a draft.
func (r *ProductImportRepository) SetMapping(ctx context.Context, workspaceID int, id int64, mapping []byte) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE product_imports SET mapping = $3, revision = revision + 1
		WHERE workspace_id = $1 AND id = $2 AND status = 'draft'`, workspaceID, id, mapping)
	return changedOne(tag, err)
}

// BarcodeOwner names a product that has one of the barcodes, or is "". The
// product added under key is left out: another worker saved this very row.
func (r *ProductImportRepository) BarcodeOwner(ctx context.Context, workspaceID int, barcodes []string, key string) (name string, err error) {
	if len(barcodes) == 0 {
		return "", nil
	}
	err = r.repos.DB.QueryRow(ctx, `
		SELECT p.name FROM product_codes c JOIN products p ON p.id = c.product_id
		WHERE c.workspace_id = $1 AND upper(c.code) = ANY($2) AND c.kind = 'barcode'
		  AND p.request_key IS DISTINCT FROM $3 LIMIT 1`, workspaceID, barcodes, key).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("look up barcodes: %w", err)
	}
	return name, nil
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
// whose worker stopped. ErrNotFound when there is none.
func (r *ProductImportRepository) Claim(ctx context.Context, token string) (domain.ProductImport, error) {
	var i domain.ProductImport
	err := r.repos.DB.QueryRow(ctx, `
		UPDATE product_imports SET status = CASE status WHEN 'queued' THEN 'running' ELSE status END,
			attempts = attempts + 1, lease_token = $1, lease_until = NOW() + interval '`+importLease+`'
		WHERE id = (
			SELECT id FROM product_imports
			WHERE status IN ('queued', 'running', 'undoing') AND (lease_until IS NULL OR lease_until < NOW())
			ORDER BY attempts, started_at NULLS LAST, id LIMIT 1 FOR UPDATE SKIP LOCKED)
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
	n := map[string]int{}
	for _, x := range rows {
		n[x.Outcome]++
	}
	tag, err := tx.Exec(ctx, `
		UPDATE product_imports SET created = created + $3, skipped = skipped + $4, failed = failed + $5,
			attempts = 1, lease_until = NOW() + interval '`+importLease+`'
		WHERE id = $1 AND lease_token = $2 AND status = 'running'`,
		i.ID, i.LeaseToken, n[domain.ImportRowCreated], n[domain.ImportRowSkipped], n[domain.ImportRowFailed])
	if err != nil {
		return fmt.Errorf("save import progress: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrImportLeaseLost
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"product_import_rows"},
		[]string{"workspace_id", "import_id", "position", "line", "name", "sku", "outcome", "reason", "product_id"},
		pgx.CopyFromSlice(len(rows), func(k int) ([]any, error) {
			x := rows[k]
			return []any{i.WorkspaceID, i.ID, x.Position, x.Line, x.Name, x.SKU, x.Outcome, x.Reason, nullIfZero(x.ProductID)}, nil
		})); err != nil {
		return fmt.Errorf("save import rows: %w", err)
	}
	return tx.Commit(ctx)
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
	AND NOT EXISTS (SELECT 1 FROM imported_order_lines d WHERE d.workspace_id = p.workspace_id AND d.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM stock_receipts s WHERE s.workspace_id = p.workspace_id AND s.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM stock_count_lines c WHERE c.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM location_stock b WHERE b.workspace_id = p.workspace_id AND b.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM product_images g WHERE g.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM product_packs k WHERE k.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM service_inquiries q WHERE q.product_id = p.id)
	AND NOT EXISTS (SELECT 1 FROM stock_movements m WHERE m.product_id = p.id AND m.reason <> 'opening'))`

// ImportKeyPrefix starts the one-time key of every product of an import.
func ImportKeyPrefix(id int64) string { return fmt.Sprintf("import-%d-", id) }

// UndoBatch deletes up to limit products that the import added and nobody
// has used or changed since, and returns how many. A product that was sold,
// ordered, counted, edited, put online or given a picture stays. Products
// are found by their one-time key, so one saved just before a crash, with no
// row recorded, is not missed; created is corrected to match.
func (r *ProductImportRepository) UndoBatch(ctx context.Context, i domain.ProductImport, limit int) (int, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// Lock the products, then check them again: a sale or edit at the same
	// moment either waits and finds no product, or is seen by the delete.
	rows, err := tx.Query(ctx, `
		SELECT p.id FROM products p
		WHERE p.workspace_id = $1 AND starts_with(p.request_key, $2) AND `+untouched+`
		ORDER BY p.id LIMIT $3 FOR UPDATE`, i.WorkspaceID, ImportKeyPrefix(i.ID), limit)
	if err != nil {
		return 0, fmt.Errorf("lock imported products: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, fmt.Errorf("lock imported products: %w", err)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM products p WHERE p.workspace_id = $1 AND p.id = ANY($2) AND `+untouched, i.WorkspaceID, ids)
	if err != nil {
		return 0, fmt.Errorf("undo import: %w", err)
	}
	n := int(tag.RowsAffected())
	tag, err = tx.Exec(ctx, `
		UPDATE product_imports SET removed = removed + $3,
			created = removed + $3 + (SELECT count(*) FROM products p WHERE p.workspace_id = $4 AND starts_with(p.request_key, $5)),
			attempts = 1, lease_until = NOW() + interval '`+importLease+`'
		WHERE id = $1 AND lease_token = $2 AND status = 'undoing'`, i.ID, i.LeaseToken, n, i.WorkspaceID, ImportKeyPrefix(i.ID))
	if err != nil {
		return 0, fmt.Errorf("save undo progress: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return 0, ErrImportLeaseLost
	}
	return n, tx.Commit(ctx)
}

// ApplyChange changes a product that is already in the catalog as approved,
// and records the row, in one transaction. A product whose figures are no
// longer those the owner was shown is left alone.
func (r *ProductImportRepository) ApplyChange(ctx context.Context, i domain.ProductImport, row domain.ProductImportRow, c domain.ImportChange) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	row.Outcome, row.Reason, row.ProductID = domain.ImportRowUpdated, "", c.ProductID
	now, err := lockFigures(ctx, tx, i.WorkspaceID, c.ProductID)
	switch {
	case errors.Is(err, ErrNotFound):
		row.Outcome, row.Reason, row.ProductID = domain.ImportRowSkipped, "This product was removed after you checked the file.", 0
	case err != nil:
		return err
	case !now.are(c, 0):
		row.Outcome, row.Reason = domain.ImportRowSkipped, "This product was sold, counted or edited after you checked the file. It is left as it is."
	default:
		if err := setFigures(ctx, tx, i, c, 1, "Import of "+i.FileName); err != nil {
			return err
		}
	}
	column, change := "updated", any(c)
	if row.Outcome == domain.ImportRowSkipped {
		column, change = "skipped", nil
	}
	tag, err := tx.Exec(ctx, `
		UPDATE product_imports SET `+column+` = `+column+` + 1, attempts = 1, lease_until = NOW() + interval '`+importLease+`'
		WHERE id = $1 AND lease_token = $2 AND status = 'running'`, i.ID, i.LeaseToken)
	if err != nil {
		return fmt.Errorf("save import progress: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrImportLeaseLost
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO product_import_rows (workspace_id, import_id, position, line, name, sku, outcome, reason, product_id, change)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		i.WorkspaceID, i.ID, row.Position, row.Line, row.Name, row.SKU, row.Outcome, row.Reason, nullIfZero(row.ProductID), change); err != nil {
		return fmt.Errorf("save import row: %w", err)
	}
	return tx.Commit(ctx)
}

// RestoreNext undoes one updated row: the product gets its old figures back
// if they are still the ones the import set. more is false when none is left.
func (r *ProductImportRepository) RestoreNext(ctx context.Context, i domain.ProductImport) (more bool, err error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	var position int
	var productID *int
	var c domain.ImportChange
	err = tx.QueryRow(ctx, `
		SELECT position, product_id, change FROM product_import_rows
		WHERE workspace_id = $1 AND import_id = $2 AND outcome = 'updated' ORDER BY position LIMIT 1`, i.WorkspaceID, i.ID).Scan(&position, &productID, &c)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read updated row: %w", err)
	}
	outcome, restored := domain.ImportRowKept, 0
	if productID != nil {
		now, err := lockFigures(ctx, tx, i.WorkspaceID, *productID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return false, err
		}
		if err == nil && now.are(c, 1) {
			if err := setFigures(ctx, tx, i, c, 0, "Undo of the import of "+i.FileName); err != nil {
				return false, err
			}
			outcome, restored = domain.ImportRowRestored, 1
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE product_import_rows SET outcome = $3 WHERE import_id = $1 AND position = $2`, i.ID, position, outcome); err != nil {
		return false, fmt.Errorf("save restored row: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		UPDATE product_imports SET restored = restored + $3, attempts = 1, lease_until = NOW() + interval '`+importLease+`'
		WHERE id = $1 AND lease_token = $2 AND status = 'undoing'`, i.ID, i.LeaseToken, restored)
	if err != nil {
		return false, fmt.Errorf("save undo progress: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, ErrImportLeaseLost
	}
	return true, tx.Commit(ctx)
}

// figures are a product's price and cost in cents, its stock, and the texts
// an import can change, by column.
type figures struct {
	price, cost, stock int64
	texts              map[string]string
	// madeToOrder is a dish that keeps no stock (#1158): a file never
	// gives it any.
	madeToOrder bool
}

// lockFigures reads them and locks the product. The workspace comes first,
// as for a sale (#544), so the two can't deadlock.
func lockFigures(ctx context.Context, tx pgx.Tx, workspaceID, productID int) (f figures, err error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR KEY SHARE`, workspaceID); err != nil {
		return f, fmt.Errorf("lock workspace: %w", err)
	}
	var name, brand, description, category string
	err = tx.QueryRow(ctx, `
		SELECT round(price * 100)::bigint, round(cost * 100)::bigint, stock_quantity, name, brand, description, category, NOT track_stock FROM products
		WHERE workspace_id = $1 AND id = $2 FOR UPDATE`, workspaceID, productID).Scan(&f.price, &f.cost, &f.stock, &name, &brand, &description, &category, &f.madeToOrder)
	f.texts = map[string]string{"name": name, "brand": brand, "description": description, "category": category}
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrNotFound
	}
	if err != nil {
		return f, fmt.Errorf("lock product: %w", err)
	}
	return f, nil
}

// are reports whether every detail that c changes has its old (0) or new (1)
// value. A stock change to a product made to order since the file was read
// never is: the row is left as it is. A dish that the change itself stocks
// again (#1432) has its stock on record checked as that change's old figure,
// or as the Counted figure the owner was shown. A product that becomes a dish
// at its price on record has that price checked as the Priced figure, when
// it is applied only: the import never changed that price, so an undo puts
// stock tracking back whatever the owner has priced it at since.
func (f figures) are(c domain.ImportChange, side int) bool {
	if c.Stock != nil && f.madeToOrder && c.MadeToOrder == nil {
		return false
	}
	if c.MadeToOrder != nil && c.MadeToOrder[side] != f.madeToOrder {
		return false
	}
	if c.Counted != nil && *c.Counted != f.stock {
		return false
	}
	if side == 0 && c.Priced != nil && *c.Priced != f.price {
		return false
	}
	for _, t := range c.Texts() {
		if f.texts[t.Key] != t.Value[side] {
			return false
		}
	}
	return (c.Price == nil || c.Price[side] == f.price) && (c.Cost == nil || c.Cost[side] == f.cost) && (c.Stock == nil || c.Stock[side] == f.stock)
}

// setFigures gives a locked product the old (0) or new (1) values of c, with
// the same history as an edit and a stock count by hand.
func setFigures(ctx context.Context, tx pgx.Tx, i domain.ProductImport, c domain.ImportChange, side int, note string) error {
	var events []string
	for _, f := range []struct {
		label, column string
		v             *[2]int64
	}{{"Price", "price", c.Price}, {"Cost", "cost", c.Cost}} {
		if f.v == nil {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE products SET `+f.column+` = $3::numeric / 100, updated_at = NOW() WHERE workspace_id = $1 AND id = $2`,
			i.WorkspaceID, c.ProductID, f.v[side]); err != nil {
			return fmt.Errorf("update %s: %w", f.column, err)
		}
		amount := func(cents int64) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) }
		events = append(events, fmt.Sprintf("%s %s → %s. %s", f.label, amount(f.v[1-side]), amount(f.v[side]), note))
	}
	var set []string
	args := []any{i.WorkspaceID, c.ProductID}
	for _, t := range c.Texts() {
		args = append(args, t.Value[side])
		set = append(set, fmt.Sprintf("%s = $%d", t.Key, len(args)))
		was, now := t.Value[1-side], t.Value[side]
		switch {
		case t.Key == "description":
			events = append(events, "Description changed. "+note)
		case was == "":
			events = append(events, fmt.Sprintf("%s set to “%s”. %s", t.Label, now, note))
		case now == "":
			events = append(events, fmt.Sprintf("%s cleared (was “%s”). %s", t.Label, was, note))
		default:
			events = append(events, fmt.Sprintf("%s “%s” → “%s”. %s", t.Label, was, now, note))
		}
	}
	if len(set) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE products SET `+strings.Join(set, ", ")+`, updated_at = NOW() WHERE workspace_id = $1 AND id = $2`, args...); err != nil {
			return fmt.Errorf("update product details: %w", err)
		}
	}
	if c.MadeToOrder != nil {
		// As the product's own page does (#1158): the stock it had stays
		// on record, untouched, and counts again if it is stocked again.
		if _, err := tx.Exec(ctx, `UPDATE products SET track_stock = NOT $3::boolean, updated_at = NOW() WHERE workspace_id = $1 AND id = $2`,
			i.WorkspaceID, c.ProductID, c.MadeToOrder[side]); err != nil {
			return fmt.Errorf("update made to order: %w", err)
		}
		switch {
		case c.MadeToOrder[side]:
			events = append(events, "Made to order: stock is no longer tracked. "+note)
		case c.Counted != nil:
			events = append(events, fmt.Sprintf("Stock is tracked again, from the %d on record. %s", *c.Counted, note))
		case c.Stock != nil:
			events = append(events, fmt.Sprintf("Stock is tracked again, counted as %d (%d were on record). %s", c.Stock[side], c.Stock[1-side], note))
		default:
			events = append(events, "Stock is tracked again. "+note)
		}
	}
	if c.Stock != nil {
		if _, err := moveStock(ctx, tx, i.WorkspaceID, c.ProductID, int(c.Stock[side]-c.Stock[1-side]), domain.StockCounted, note, 0, i.User); err != nil {
			return err
		}
	}
	return logEvents(ctx, tx, i.WorkspaceID, c.ProductID, i.User, events...)
}

// DropOldDrafts deletes uploads nobody approved within a week, and menus that
// couldn't be read.
func (r *ProductImportRepository) DropOldDrafts(ctx context.Context) error {
	_, err := r.repos.DB.Exec(ctx, `DELETE FROM product_imports WHERE status IN ('draft', 'reading', 'unread') AND created_at < NOW() - interval '7 days'`)
	return err
}
