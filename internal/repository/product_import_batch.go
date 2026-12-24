package repository

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Imports work in batches (#1415): one transaction and a fixed number of
// round trips for a hundred rows, not a dozen round trips for each. A sale
// in the same business waits for a batch at most, so batches stay small.

// ErrImportBatch: something in a batch can't be saved, and nothing of the
// batch was. The rows have to be added one at a time to find which.
var ErrImportBatch = errors.New("a row of the batch was refused")

// AddRows adds a batch's new products and records what happened to its rows
// in one transaction, so a row is never added without being recorded, and
// only by the machine that holds the import. products are the new ones by
// row position, normalized, valid and with their one-time keys; each gets
// the same codes and history as one added by hand.
func (r *ProductImportRepository) AddRows(ctx context.Context, i domain.ProductImport, rows []domain.ProductImportRow, products map[int]domain.Product) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := saveProgress(ctx, tx, i, rows); err != nil {
		return err
	}
	if len(products) > 0 {
		ids, err := addProducts(ctx, tx, i, products)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && (strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "23")) {
			return fmt.Errorf("%w: %w", ErrImportBatch, err)
		}
		if err != nil {
			return err
		}
		rows = slices.Clone(rows)
		for k, x := range rows {
			if p, ok := products[x.Position]; ok {
				rows[k].ProductID, rows[k].SKU = ids[p.RequestKey], p.SKU
			}
		}
	}
	if err := saveRows(ctx, tx, i, rows, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// addProducts is productRepository.create for many products of an import.
func addProducts(ctx context.Context, tx pgx.Tx, i domain.ProductImport, byRow map[int]domain.Product) (map[string]int, error) {
	products := make([]domain.Product, 0, len(byRow))
	for _, n := range slices.Sorted(maps.Keys(byRow)) {
		products = append(products, byRow[n])
	}
	// A code must be free in the catalog and used once in the batch,
	// ignoring case.
	seen := map[string]bool{}
	var codes []string
	for _, p := range products {
		for _, c := range append([]string{p.SKU}, p.Barcodes...) {
			if seen[strings.ToUpper(c)] {
				return nil, ErrImportBatch
			}
			seen[strings.ToUpper(c)] = true
			codes = append(codes, c)
		}
	}
	const upper = `ANY (ARRAY(SELECT upper(c) FROM unnest($2::text[]) c))`
	var taken bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM products WHERE workspace_id = $1 AND upper(sku) = `+upper+`)
		    OR EXISTS (SELECT 1 FROM product_codes WHERE workspace_id = $1 AND upper(code) = `+upper+`)`, i.WorkspaceID, codes).Scan(&taken); err != nil {
		return nil, fmt.Errorf("check codes: %w", err)
	}
	if taken {
		return nil, ErrImportBatch
	}
	families, err := addFamilies(ctx, tx, i.WorkspaceID, products)
	if err != nil {
		return nil, err
	}
	if err := copyRows(ctx, tx, "products", []string{"workspace_id", "sku", "name", "brand", "description", "category", "unit",
		"price", "wholesale_price", "cost", "stock_quantity", "reorder_level", "status",
		"family_id", "variant", "manufacturer", "part_number", "attributes", "request_key"}, len(products), func(k int) []any {
		p := products[k]
		if p.Attributes == nil {
			p.Attributes = map[string]string{}
		}
		return []any{p.WorkspaceID, p.SKU, p.Name, p.Brand, p.Description, p.Category, p.Unit,
			p.Price, p.WholesalePrice, p.Cost, p.StockQuantity, p.ReorderLevel, p.Status,
			nullIfZero(families[strings.ToLower(p.Family)]), p.Variant, p.Manufacturer, p.PartNumber, p.Attributes, p.RequestKey}
	}); err != nil {
		return nil, err
	}
	keys := make([]string, len(products))
	for k, p := range products {
		keys[k] = p.RequestKey
	}
	ids, err := requestKeys(ctx, tx, i.WorkspaceID, keys)
	if err != nil {
		return nil, err
	}
	if len(ids) != len(products) {
		return nil, fmt.Errorf("added %d of %d products", len(ids), len(products))
	}
	type code struct {
		product int
		code    string
	}
	var barcodes []code
	var stocked []domain.Product
	for _, p := range products {
		for _, b := range p.Barcodes {
			barcodes = append(barcodes, code{ids[p.RequestKey], b})
		}
		if p.StockQuantity != 0 {
			stocked = append(stocked, p)
		}
	}
	return ids, errors.Join(
		copyRows(ctx, tx, "product_codes", []string{"workspace_id", "product_id", "kind", "code"}, len(barcodes), func(k int) []any {
			return []any{i.WorkspaceID, barcodes[k].product, "barcode", barcodes[k].code}
		}),
		copyRows(ctx, tx, "stock_movements", []string{"workspace_id", "product_id", "change", "balance", "reason", "note", "user_id", "user_email"}, len(stocked), func(k int) []any {
			p := stocked[k]
			return []any{i.WorkspaceID, ids[p.RequestKey], p.StockQuantity, p.StockQuantity, domain.StockOpening, "", nullIfZero(i.User.ID), i.User.Email}
		}),
		copyRows(ctx, tx, "product_events", []string{"workspace_id", "product_id", "summary", "user_id", "user_email"}, len(products), func(k int) []any {
			return []any{i.WorkspaceID, ids[products[k].RequestKey], "Added the product", nullIfZero(i.User.ID), i.User.Email}
		}),
	)
}

// addFamilies finds or adds the products' families: IDs by name in lower
// case.
func addFamilies(ctx context.Context, tx pgx.Tx, workspaceID int, products []domain.Product) (map[string]int, error) {
	names := map[string]string{}
	for _, p := range products {
		if k := strings.ToLower(p.Family); k != "" && names[k] == "" {
			names[k] = p.Family
		}
	}
	out := map[string]int{}
	if len(names) == 0 {
		return out, nil
	}
	// In order, so that two imports can't wait for each other.
	var list []string
	for _, k := range slices.Sorted(maps.Keys(names)) {
		list = append(list, names[k])
	}
	if _, err := tx.Exec(ctx, `INSERT INTO product_families (workspace_id, name) SELECT $1, unnest($2::text[])
		ON CONFLICT (workspace_id, lower(name)) DO NOTHING`, workspaceID, list); err != nil {
		return nil, fmt.Errorf("add families: %w", err)
	}
	rows, err := tx.Query(ctx, `SELECT f.id, n FROM unnest($2::text[]) n JOIN product_families f ON f.workspace_id = $1 AND lower(f.name) = lower(n)`, workspaceID, list)
	if err != nil {
		return nil, fmt.Errorf("read families: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("scan family: %w", err)
		}
		out[strings.ToLower(name)] = id
	}
	return out, rows.Err()
}

// ApplyChanges changes products that are already in the catalog as approved,
// and records their rows, in one transaction. changes are by row position. A
// product whose figures are no longer those the owner was shown is left
// alone.
func (r *ProductImportRepository) ApplyChanges(ctx context.Context, i domain.ProductImport, rows []domain.ProductImportRow, changes map[int]domain.ImportChange) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	var ids []int
	for _, x := range rows {
		ids = append(ids, changes[x.Position].ProductID)
	}
	now, err := lockFigures(ctx, tx, i.WorkspaceID, ids)
	if err != nil {
		return err
	}
	rows = slices.Clone(rows)
	var apply []domain.ImportChange
	for k := range rows {
		x, c := &rows[k], changes[rows[k].Position]
		f, there := now[c.ProductID]
		x.Outcome, x.Reason, x.ProductID = domain.ImportRowUpdated, "", c.ProductID
		switch {
		case !there:
			x.Outcome, x.Reason, x.ProductID = domain.ImportRowSkipped, "This product was removed after you checked the file.", 0
		case !f.are(c, 0):
			x.Outcome, x.Reason = domain.ImportRowSkipped, "This product was sold, counted or edited after you checked the file. It is left as it is."
		default:
			apply = append(apply, c)
		}
	}
	if err := setFigures(ctx, tx, i, apply, 1, "Import of "+i.FileName); err != nil {
		return err
	}
	if err := saveProgress(ctx, tx, i, rows); err != nil {
		return err
	}
	if err := saveRows(ctx, tx, i, rows, changes); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RestoreBatch undoes up to limit updated rows after position after: a
// product gets its old figures back if they are still the ones the import
// set. last is the position of the last one; more is false when none was
// left.
func (r *ProductImportRepository) RestoreBatch(ctx context.Context, i domain.ProductImport, after, limit int) (last int, more bool, err error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	type row struct {
		position  int
		productID *int
		change    domain.ImportChange
	}
	found, err := tx.Query(ctx, `
		SELECT position, product_id, change FROM product_import_rows
		WHERE workspace_id = $1 AND import_id = $2 AND outcome = 'updated' AND position > $3 ORDER BY position LIMIT $4`, i.WorkspaceID, i.ID, after, limit)
	if err != nil {
		return 0, false, fmt.Errorf("read updated rows: %w", err)
	}
	rows, err := pgx.CollectRows(found, func(r pgx.CollectableRow) (x row, err error) {
		return x, r.Scan(&x.position, &x.productID, &x.change)
	})
	if err != nil {
		return 0, false, fmt.Errorf("read updated rows: %w", err)
	}
	if len(rows) == 0 {
		return 0, false, nil
	}
	var ids []int
	for _, x := range rows {
		if x.productID != nil {
			ids = append(ids, *x.productID)
		}
	}
	now, err := lockFigures(ctx, tx, i.WorkspaceID, ids)
	if err != nil {
		return 0, false, err
	}
	var restore []domain.ImportChange
	restored := []int{}
	for _, x := range rows {
		if x.productID != nil {
			if f, there := now[*x.productID]; there && f.are(x.change, 1) {
				x.change.ProductID = *x.productID
				restore, restored = append(restore, x.change), append(restored, x.position)
			}
		}
	}
	if err := setFigures(ctx, tx, i, restore, 0, "Undo of the import of "+i.FileName); err != nil {
		return 0, false, err
	}
	// The range keeps this to a few rows of the index even when Postgres has
	// no figures about the table yet and would read the whole import.
	if _, err := tx.Exec(ctx, `
		UPDATE product_import_rows SET outcome = CASE WHEN position = ANY($2) THEN 'restored' ELSE 'kept' END
		WHERE import_id = $1 AND outcome = 'updated' AND position BETWEEN $3 AND $4`,
		i.ID, restored, rows[0].position, rows[len(rows)-1].position); err != nil {
		return 0, false, fmt.Errorf("save restored rows: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		UPDATE product_imports SET restored = restored + $3, attempts = 1, lease_until = NOW() + interval '`+importLease+`'
		WHERE id = $1 AND lease_token = $2 AND status = 'undoing'`, i.ID, i.LeaseToken, len(restored))
	if err != nil {
		return 0, false, fmt.Errorf("save undo progress: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return 0, false, ErrImportLeaseLost
	}
	return rows[len(rows)-1].position, true, tx.Commit(ctx)
}

// figures are a product's price and cost in cents, and its stock.
type figures struct{ price, cost, stock int64 }

// lockFigures reads the products' figures and locks them, by product ID. The
// workspace comes first, as for a sale (#544), and the products in order,
// so the two can't deadlock. Products that are gone are left out.
func lockFigures(ctx context.Context, tx pgx.Tx, workspaceID int, ids []int) (map[int]figures, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR KEY SHARE`, workspaceID); err != nil {
		return nil, fmt.Errorf("lock workspace: %w", err)
	}
	rows, err := tx.Query(ctx, `
		SELECT id, round(price * 100)::bigint, round(cost * 100)::bigint, stock_quantity FROM products
		WHERE workspace_id = $1 AND id = ANY($2) ORDER BY id FOR UPDATE`, workspaceID, ids)
	if err != nil {
		return nil, fmt.Errorf("lock products: %w", err)
	}
	defer rows.Close()
	out := map[int]figures{}
	for rows.Next() {
		var id int
		var f figures
		if err := rows.Scan(&id, &f.price, &f.cost, &f.stock); err != nil {
			return nil, fmt.Errorf("lock products: %w", err)
		}
		out[id] = f
	}
	return out, rows.Err()
}

// are reports whether every figure that c changes has its old (0) or new (1)
// value.
func (f figures) are(c domain.ImportChange, side int) bool {
	return (c.Price == nil || c.Price[side] == f.price) && (c.Cost == nil || c.Cost[side] == f.cost) && (c.Stock == nil || c.Stock[side] == f.stock)
}

// setFigures gives locked products the old (0) or new (1) values of their
// changes, with the same history as an edit and a stock count by hand.
func setFigures(ctx context.Context, tx pgx.Tx, i domain.ProductImport, changes []domain.ImportChange, side int, note string) error {
	if len(changes) == 0 {
		return nil
	}
	var ids []int
	var prices, costs, stocks []*int64
	type event struct {
		product int
		summary string
	}
	var events []event
	var counted []domain.ImportChange
	amount := func(cents int64) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) }
	for _, c := range changes {
		value := func(v *[2]int64) *int64 {
			if v == nil {
				return nil
			}
			return &v[side]
		}
		ids = append(ids, c.ProductID)
		prices, costs, stocks = append(prices, value(c.Price)), append(costs, value(c.Cost)), append(stocks, value(c.Stock))
		for _, f := range []struct {
			label string
			v     *[2]int64
		}{{"Price", c.Price}, {"Cost", c.Cost}} {
			if f.v != nil {
				events = append(events, event{c.ProductID, fmt.Sprintf("%s %s → %s. %s", f.label, amount(f.v[1-side]), amount(f.v[side]), note)})
			}
		}
		if c.Stock != nil && c.Stock[0] != c.Stock[1] {
			counted = append(counted, c)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE products p SET price = COALESCE(c.price::numeric / 100, p.price), cost = COALESCE(c.cost::numeric / 100, p.cost),
			stock_quantity = COALESCE(c.stock, p.stock_quantity), updated_at = NOW()
		FROM unnest($2::bigint[], $3::bigint[], $4::bigint[], $5::bigint[]) AS c(id, price, cost, stock)
		WHERE p.workspace_id = $1 AND p.id = c.id`, i.WorkspaceID, ids, prices, costs, stocks); err != nil {
		return fmt.Errorf("update products: %w", err)
	}
	return errors.Join(
		copyRows(ctx, tx, "stock_movements", []string{"workspace_id", "product_id", "change", "balance", "reason", "note", "user_id", "user_email"}, len(counted), func(k int) []any {
			c := counted[k]
			return []any{i.WorkspaceID, c.ProductID, c.Stock[side] - c.Stock[1-side], c.Stock[side], domain.StockCounted, note, nullIfZero(i.User.ID), i.User.Email}
		}),
		copyRows(ctx, tx, "product_events", []string{"workspace_id", "product_id", "summary", "user_id", "user_email"}, len(events), func(k int) []any {
			return []any{i.WorkspaceID, events[k].product, events[k].summary, nullIfZero(i.User.ID), i.User.Email}
		}),
	)
}

// CatalogEntry is what a file is compared with of a product.
type CatalogEntry struct {
	ID                                 int
	SKU, Name, Family, Variant, Status string
	Price, Cost                        float64
	Stock                              int
}

// CatalogCode is a barcode of a product, or a barcode or SKU of its pack.
type CatalogCode struct {
	Code      string
	ProductID int
	Pack      string // the pack's name, "" for the product itself
}

func (r *productRepository) CatalogCodes(ctx context.Context, workspaceID int) ([]CatalogEntry, []CatalogCode, error) {
	var n, m int
	if err := r.repos.DB.QueryRow(ctx, `SELECT (SELECT count(*) FROM products WHERE workspace_id = $1), (SELECT count(*) FROM product_codes WHERE workspace_id = $1)`,
		workspaceID).Scan(&n, &m); err != nil {
		return nil, nil, fmt.Errorf("count catalog: %w", err)
	}
	// Made in their full size: growing would take two and a half times it.
	entries, codes := make([]CatalogEntry, 0, n+n/50), make([]CatalogCode, 0, m+m/50)
	rows, err := r.repos.DB.Query(ctx, `
		SELECT p.id, p.sku, p.name, COALESCE(f.name, ''), p.variant, p.status, p.price::float8, p.cost::float8, p.stock_quantity
		FROM products p LEFT JOIN product_families f ON f.workspace_id = p.workspace_id AND f.id = p.family_id
		WHERE p.workspace_id = $1 ORDER BY p.id`, workspaceID)
	if err != nil {
		return nil, nil, fmt.Errorf("read catalog: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var e CatalogEntry
		if err := rows.Scan(&e.ID, &e.SKU, &e.Name, &e.Family, &e.Variant, &e.Status, &e.Price, &e.Cost, &e.Stock); err != nil {
			return nil, nil, fmt.Errorf("scan catalog: %w", err)
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read catalog: %w", err)
	}
	rows, err = r.repos.DB.Query(ctx, `
		SELECT c.code, c.product_id, COALESCE(k.name, '') FROM product_codes c LEFT JOIN product_packs k ON k.id = c.pack_id
		WHERE c.workspace_id = $1 ORDER BY c.id`, workspaceID)
	if err != nil {
		return nil, nil, fmt.Errorf("read catalog codes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c CatalogCode
		if err := rows.Scan(&c.Code, &c.ProductID, &c.Pack); err != nil {
			return nil, nil, fmt.Errorf("scan catalog code: %w", err)
		}
		codes = append(codes, c)
	}
	return entries, codes, rows.Err()
}
