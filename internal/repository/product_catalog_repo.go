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

// ErrCodeTaken is returned when a SKU or barcode already belongs to another
// product (or pack) in the workspace.
type ErrCodeTaken struct {
	Code        string
	ProductID   int
	ProductName string
}

// Unwrap makes errors.Is(err, ErrDuplicate) true.
func (e *ErrCodeTaken) Unwrap() error { return ErrDuplicate }

func (e *ErrCodeTaken) Error() string {
	return fmt.Sprintf("%s already belongs to %s", e.Code, e.ProductName)
}

// ErrEditConflict is returned when a product changed since it was loaded
// for editing.
var ErrEditConflict = errors.New("the product was changed by someone else")

// ErrStockNotTracked is returned when someone changes, counts or receives
// the stock of a made-to-order product, which has none (#1158).
var ErrStockNotTracked = errors.New("this product is made to order, so its stock is not tracked")

// ErrDishesHeld is returned when a product would become made to order while
// that is held (domain.HoldDishes).
var ErrDishesHeld = errors.New("made to order is not open yet")

// ErrStockOnHand is returned when a product with units on hand would become
// made to order: they would leave every count and stay in the books (#1433).
type ErrStockOnHand struct{ Units int }

func (e *ErrStockOnHand) Error() string {
	return fmt.Sprintf("%d units are still on hand", e.Units)
}

// ErrStockBelowZero is returned when a stock change would leave less than
// none. Available is what's on hand.
type ErrStockBelowZero struct{ Available int }

func (e *ErrStockBelowZero) Error() string { return fmt.Sprintf("only %d on hand", e.Available) }

// CodeOwner is what a scanned code means: a product, and a pack of it when
// PackID is not 0.
type CodeOwner struct {
	ProductID   int
	ProductName string
	PackID      int
	Kind        string // "sku" (a product's own SKU or a pack's) or "barcode"
}

// db is what both a pool and a transaction can do.
type db interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// lookupCode finds what code means in the workspace: a product SKU, or a
// barcode or pack SKU. ok is false when it means nothing.
func lookupCode(ctx context.Context, q db, workspaceID int, code string) (CodeOwner, bool, error) {
	var o CodeOwner
	err := q.QueryRow(ctx, `
		SELECT p.id, p.name, 0, 'sku' FROM products p
		WHERE p.workspace_id = $1 AND upper(p.sku) = upper($2)
		UNION ALL
		SELECT p.id, p.name, COALESCE(c.pack_id, 0), c.kind FROM product_codes c JOIN products p ON p.id = c.product_id
		WHERE c.workspace_id = $1 AND upper(c.code) = upper($2)
		LIMIT 1`, workspaceID, code).Scan(&o.ProductID, &o.ProductName, &o.PackID, &o.Kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return CodeOwner{}, false, nil
	}
	if err != nil {
		return CodeOwner{}, false, fmt.Errorf("lookup code: %w", err)
	}
	return o, true, nil
}

// checkCodesFree returns *ErrCodeTaken for the first code that already
// means something other than product productID (0 for a new product).
// packID is the pack the codes are for (0 for the product itself).
func checkCodesFree(ctx context.Context, q db, workspaceID, productID, packID int, codes []string) error {
	for _, c := range codes {
		if c == "" {
			continue
		}
		o, ok, err := lookupCode(ctx, q, workspaceID, c)
		if err != nil {
			return err
		}
		if ok && (o.ProductID != productID || o.PackID != packID) {
			return &ErrCodeTaken{Code: c, ProductID: o.ProductID, ProductName: o.ProductName}
		}
	}
	return nil
}

// replaceCodes sets the barcodes (and pack SKU) of a product or pack.
func replaceCodes(ctx context.Context, tx pgx.Tx, workspaceID, productID, packID int, sku string, barcodes []string) error {
	if _, err := tx.Exec(ctx,
		`DELETE FROM product_codes WHERE product_id = $1 AND COALESCE(pack_id, 0) = $2`, productID, packID); err != nil {
		return fmt.Errorf("clear codes: %w", err)
	}
	add := func(kind, code string) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO product_codes (workspace_id, product_id, pack_id, kind, code)
			VALUES ($1, $2, NULLIF($3, 0), $4, $5)`, workspaceID, productID, packID, kind, code)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return &ErrCodeTaken{Code: code}
		}
		return err
	}
	if sku != "" {
		if err := add("sku", sku); err != nil {
			return err
		}
	}
	for _, b := range barcodes {
		if err := add("barcode", b); err != nil {
			return err
		}
	}
	return nil
}

func logEvents(ctx context.Context, tx pgx.Tx, workspaceID, productID int, by domain.User, summaries ...string) error {
	for _, s := range summaries {
		if _, err := tx.Exec(ctx, `
			INSERT INTO product_events (workspace_id, product_id, summary, user_id, user_email)
			VALUES ($1, $2, $3, $4, $5)`, workspaceID, productID, s, nullIfZero(by.ID), by.Email); err != nil {
			return fmt.Errorf("log event: %w", err)
		}
	}
	return nil
}

// moveStock changes a locked product's stock by change, records why, and
// returns the new balance. *ErrStockBelowZero when it would go negative.
// It does not look at products.track_stock: a sale takes stock only for
// products tracked at that moment, and a cancel or return puts back what
// that sale took (order_items.stock_tracked), whatever the product's setting
// is by then (#1158).
func moveStock(ctx context.Context, tx pgx.Tx, workspaceID, productID, change int, reason, note string, orderID int, by domain.User) (int, error) {
	return moveStockKeyed(ctx, tx, workspaceID, productID, change, reason, note, orderID, by, "")
}

// moveStockKeyed is moveStock recording the form's one-time key ("" for
// none) on the movement.
func moveStockKeyed(ctx context.Context, tx pgx.Tx, workspaceID, productID, change int, reason, note string, orderID int, by domain.User, key string) (int, error) {
	if change == 0 {
		var bal int
		err := tx.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, productID).Scan(&bal)
		return bal, err
	}
	var bal int
	err := tx.QueryRow(ctx, `
		UPDATE products SET stock_quantity = stock_quantity + $2, updated_at = NOW()
		WHERE id = $1 AND stock_quantity + $2 >= 0
		RETURNING stock_quantity`, productID, change).Scan(&bal)
	if errors.Is(err, pgx.ErrNoRows) {
		var have int
		if err := tx.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, productID).Scan(&have); err != nil {
			return 0, fmt.Errorf("read stock: %w", err)
		}
		return 0, &ErrStockBelowZero{Available: have}
	}
	if err != nil {
		return 0, fmt.Errorf("move stock: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, note, order_id, user_id, user_email, request_key)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, 0), $8, $9, NULLIF($10, ''))`,
		workspaceID, productID, change, bal, reason, note, orderID, nullIfZero(by.ID), by.Email, key); err != nil {
		return 0, fmt.Errorf("record stock movement: %w", err)
	}
	return bal, nil
}

// loadCatalogExtras fills in barcodes, packs (with their codes and tiers)
// and tiers for the given products, which must be in the workspace.
func loadCatalogExtras(ctx context.Context, q db, workspaceID int, products []domain.Product) error {
	if len(products) == 0 {
		return nil
	}
	index := map[int]int{}
	ids := make([]int, len(products))
	for i, p := range products {
		index[p.ID] = i
		ids[i] = p.ID
	}

	packs := map[int]*domain.Pack{} // by pack id
	rows, err := q.Query(ctx, `
		SELECT id, product_id, name, units, price::float8, wholesale_price::float8, active
		FROM product_packs WHERE workspace_id = $1 AND product_id = ANY($2) ORDER BY product_id, units`, workspaceID, ids)
	if err != nil {
		return fmt.Errorf("list packs: %w", err)
	}
	for rows.Next() {
		var pk domain.Pack
		if err := rows.Scan(&pk.ID, &pk.ProductID, &pk.Name, &pk.Units, &pk.Price, &pk.WholesalePrice, &pk.Active); err != nil {
			rows.Close()
			return fmt.Errorf("scan pack: %w", err)
		}
		p := &products[index[pk.ProductID]]
		p.Packs = append(p.Packs, pk)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range products {
		for j := range products[i].Packs {
			packs[products[i].Packs[j].ID] = &products[i].Packs[j]
		}
	}

	rows, err = q.Query(ctx, `
		SELECT product_id, COALESCE(pack_id, 0), kind, code FROM product_codes
		WHERE workspace_id = $1 AND product_id = ANY($2) ORDER BY id`, workspaceID, ids)
	if err != nil {
		return fmt.Errorf("list codes: %w", err)
	}
	for rows.Next() {
		var pid, packID int
		var kind, code string
		if err := rows.Scan(&pid, &packID, &kind, &code); err != nil {
			rows.Close()
			return fmt.Errorf("scan code: %w", err)
		}
		if packID == 0 {
			if kind == "barcode" {
				products[index[pid]].Barcodes = append(products[index[pid]].Barcodes, code)
			}
			continue
		}
		if pk := packs[packID]; pk != nil {
			if kind == "sku" {
				pk.SKU = code
			} else {
				pk.Barcodes = append(pk.Barcodes, code)
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	rows, err = q.Query(ctx, `
		SELECT product_id, COALESCE(pack_id, 0), min_qty, price::float8 FROM price_tiers
		WHERE workspace_id = $1 AND product_id = ANY($2) ORDER BY product_id, pack_id NULLS FIRST, min_qty`, workspaceID, ids)
	if err != nil {
		return fmt.Errorf("list tiers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var pid, packID int
		var t domain.PriceTier
		if err := rows.Scan(&pid, &packID, &t.MinQty, &t.Price); err != nil {
			return fmt.Errorf("scan tier: %w", err)
		}
		if packID == 0 {
			products[index[pid]].Tiers = append(products[index[pid]].Tiers, t)
		} else if pk := packs[packID]; pk != nil {
			pk.Tiers = append(pk.Tiers, t)
		}
	}
	return rows.Err()
}

func (r *productRepository) Get(ctx context.Context, workspaceID, id int) (domain.Product, error) {
	var p domain.Product
	err := r.repos.DB.QueryRow(ctx, `
		SELECT `+productColumns+`
		FROM products p
		LEFT JOIN product_images i ON i.product_id = p.id
        LEFT JOIN product_families f ON f.workspace_id=p.workspace_id AND f.id=p.family_id
		WHERE p.workspace_id = $1 AND p.id = $2`, workspaceID, id).Scan(productDest(&p)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Product{}, ErrNotFound
	}
	if err != nil {
		return domain.Product{}, fmt.Errorf("get product: %w", err)
	}
	list := []domain.Product{p}
	if err := loadCatalogExtras(ctx, r.repos.DB, workspaceID, list); err != nil {
		return domain.Product{}, err
	}
	return list[0], nil
}

func (r *productRepository) Lookup(ctx context.Context, workspaceID int, code string) (CodeOwner, bool, error) {
	return lookupCode(ctx, r.repos.DB, workspaceID, strings.TrimSpace(code))
}

func (r *productRepository) Update(ctx context.Context, p domain.Product, version time.Time, by domain.User, changes []string) (domain.Product, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return domain.Product{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)

	p, err = updateProductTx(ctx, tx, p, version, by, changes)
	if err != nil {
		return domain.Product{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Product{}, fmt.Errorf("commit: %w", err)
	}
	return p, nil
}

// updateProductTx is Update inside the caller's transaction.
func updateProductTx(ctx context.Context, tx pgx.Tx, p domain.Product, version time.Time, by domain.User, changes []string) (domain.Product, error) {
	// Lock the workspace before the product, as a sale does (#544): the
	// history line written below refers to it.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR KEY SHARE`, p.WorkspaceID); err != nil {
		return domain.Product{}, fmt.Errorf("lock workspace: %w", err)
	}
	if err := checkCodesFree(ctx, tx, p.WorkspaceID, p.ID, 0, append([]string{p.SKU}, p.Barcodes...)); err != nil {
		return domain.Product{}, err
	}
	familyID, err := resolveFamily(ctx, tx, &p)
	if err != nil {
		return domain.Product{}, err
	}
	if p.MadeToOrder {
		// Locked, so that nothing is sold or received in between: the lock the
		// update below takes anyway, at the same point.
		var tracked bool
		var units int
		err := tx.QueryRow(ctx, `SELECT track_stock, stock_quantity FROM products WHERE workspace_id = $1 AND id = $2 FOR NO KEY UPDATE`,
			p.WorkspaceID, p.ID).Scan(&tracked, &units)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return domain.Product{}, ErrNotFound
		case err != nil:
			return domain.Product{}, fmt.Errorf("lock product: %w", err)
		case tracked && domain.DishesHeld():
			return domain.Product{}, ErrDishesHeld
		case tracked && units != 0:
			return domain.Product{}, &ErrStockOnHand{Units: units}
		}
	}
	err = tx.QueryRow(ctx, `
		UPDATE products SET sku = $3, name = $4, brand = $5, description = $6, category = $7, unit = $8,
		       price = $9, wholesale_price = $10, cost = $11, reorder_level = $12, status = $13, family_id=NULLIF($15::bigint,0),variant=$16,manufacturer=$17,part_number=$18,attributes=$19, track_stock = NOT $20::boolean, updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND updated_at = $14
		RETURNING updated_at`,
		p.WorkspaceID, p.ID, p.SKU, p.Name, p.Brand, p.Description, p.Category, p.Unit,
		p.Price, p.WholesalePrice, p.Cost, p.ReorderLevel, p.Status, version, familyID, p.Variant, p.Manufacturer, p.PartNumber, p.Attributes, p.MadeToOrder,
	).Scan(&p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products WHERE workspace_id = $1 AND id = $2)`, p.WorkspaceID, p.ID).Scan(&exists)
		if !exists {
			return domain.Product{}, ErrNotFound
		}
		return domain.Product{}, ErrEditConflict
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		if pgErr.ConstraintName == "product_variant_unique" {
			return domain.Product{}, ErrVariantTaken
		}
		return domain.Product{}, &ErrCodeTaken{Code: p.SKU}
	}
	if err != nil {
		return domain.Product{}, fmt.Errorf("update product: %w", err)
	}
	if err := replaceCodes(ctx, tx, p.WorkspaceID, p.ID, 0, "", p.Barcodes); err != nil {
		return domain.Product{}, err
	}
	if err := logEvents(ctx, tx, p.WorkspaceID, p.ID, by, changes...); err != nil {
		return domain.Product{}, err
	}
	return p, nil
}

func (r *productRepository) SavePack(ctx context.Context, workspaceID, productID int, pk domain.Pack, by domain.User, summary string) (domain.Pack, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return domain.Pack{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products WHERE workspace_id = $1 AND id = $2)`,
		workspaceID, productID).Scan(&exists); err != nil {
		return domain.Pack{}, fmt.Errorf("check product: %w", err)
	}
	if !exists {
		return domain.Pack{}, ErrNotFound
	}
	if err := checkCodesFree(ctx, tx, workspaceID, productID, pk.ID, append([]string{pk.SKU}, pk.Barcodes...)); err != nil {
		return domain.Pack{}, err
	}
	if pk.ID == 0 {
		err = tx.QueryRow(ctx, `
			INSERT INTO product_packs (workspace_id, product_id, name, units, price, wholesale_price, active)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
			workspaceID, productID, pk.Name, pk.Units, pk.Price, pk.WholesalePrice, pk.Active).Scan(&pk.ID)
	} else {
		err = tx.QueryRow(ctx, `
			UPDATE product_packs SET name = $4, units = $5, price = $6, wholesale_price = $7, active = $8, updated_at = NOW()
			WHERE workspace_id = $1 AND product_id = $2 AND id = $3 RETURNING id`,
			workspaceID, productID, pk.ID, pk.Name, pk.Units, pk.Price, pk.WholesalePrice, pk.Active).Scan(&pk.ID)
	}
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return domain.Pack{}, ErrNotFound
	case errors.As(err, &pgErr) && pgErr.Code == "23505":
		return domain.Pack{}, ErrDuplicate // same number of units twice
	case err != nil:
		return domain.Pack{}, fmt.Errorf("save pack: %w", err)
	}
	pk.ProductID = productID
	if err := replaceCodes(ctx, tx, workspaceID, productID, pk.ID, pk.SKU, pk.Barcodes); err != nil {
		return domain.Pack{}, err
	}
	if err := logEvents(ctx, tx, workspaceID, productID, by, summary); err != nil {
		return domain.Pack{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE products SET updated_at = NOW() WHERE id = $1`, productID); err != nil {
		return domain.Pack{}, err
	}
	return pk, tx.Commit(ctx)
}

func (r *productRepository) SetSoldOut(ctx context.Context, workspaceID, id int, soldOut bool, by domain.User) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// Lock the workspace before the product, as a sale does (#544): the
	// history line written below refers to it.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR KEY SHARE`, workspaceID); err != nil {
		return fmt.Errorf("lock workspace: %w", err)
	}
	var was bool
	err = tx.QueryRow(ctx, `SELECT sold_out FROM products WHERE workspace_id = $1 AND id = $2 AND NOT track_stock FOR UPDATE`, workspaceID, id).Scan(&was)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock product: %w", err)
	}
	if was == soldOut { // a second tap
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE products SET sold_out = $2, updated_at = NOW() WHERE id = $1`, id, soldOut); err != nil {
		return fmt.Errorf("save sold out: %w", err)
	}
	summary := "Back on sale"
	if soldOut {
		summary = "Marked sold out for now"
	}
	if err := logEvents(ctx, tx, workspaceID, id, by, summary); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *productRepository) DeletePack(ctx context.Context, workspaceID, productID, packID int, by domain.User, summary string) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM product_packs WHERE workspace_id = $1 AND product_id = $2 AND id = $3`,
		workspaceID, productID, packID)
	if err != nil {
		return fmt.Errorf("delete pack: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := logEvents(ctx, tx, workspaceID, productID, by, summary); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE products SET updated_at = NOW() WHERE id = $1`, productID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *productRepository) SetTiers(ctx context.Context, workspaceID, productID, packID int, tiers []domain.PriceTier, by domain.User, summary string) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	var ok bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM products WHERE workspace_id = $1 AND id = $2)
		   AND ($3 = 0 OR EXISTS (SELECT 1 FROM product_packs WHERE product_id = $2 AND id = $3))`,
		workspaceID, productID, packID).Scan(&ok); err != nil {
		return fmt.Errorf("check product: %w", err)
	}
	if !ok {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `DELETE FROM price_tiers WHERE product_id = $1 AND COALESCE(pack_id, 0) = $2`, productID, packID); err != nil {
		return fmt.Errorf("clear tiers: %w", err)
	}
	for _, t := range tiers {
		if _, err := tx.Exec(ctx, `
			INSERT INTO price_tiers (workspace_id, product_id, pack_id, min_qty, price) VALUES ($1, $2, NULLIF($3, 0), $4, $5)`,
			workspaceID, productID, packID, t.MinQty, t.Price); err != nil {
			return fmt.Errorf("add tier: %w", err)
		}
	}
	if err := logEvents(ctx, tx, workspaceID, productID, by, summary); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE products SET updated_at = NOW() WHERE id = $1`, productID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *productRepository) AdjustStock(ctx context.Context, workspaceID, productID int, change int, setTo *int, reason, note string, by domain.User) (domain.StockMovement, error) {
	return r.adjustStock(ctx, workspaceID, productID, change, setTo, reason, note, by, "")
}

func (r *productRepository) AdjustStockOnce(ctx context.Context, workspaceID, productID int, change int, key, reason, note string, by domain.User) (domain.StockMovement, error) {
	if !validReceiptKey(key) {
		return domain.StockMovement{}, ErrFormKey
	}
	return r.adjustStock(ctx, workspaceID, productID, change, nil, reason, note, by, key)
}

func (r *productRepository) adjustStock(ctx context.Context, workspaceID, productID int, change int, setTo *int, reason, note string, by domain.User, key string) (domain.StockMovement, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return domain.StockMovement{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// Lock the workspace before the product, as a sale does (#544), so a
	// count or write-off saved beside a sale cannot deadlock with it.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR KEY SHARE`, workspaceID); err != nil {
		return domain.StockMovement{}, fmt.Errorf("lock workspace: %w", err)
	}
	var have int
	var tracked bool
	err = tx.QueryRow(ctx, `SELECT stock_quantity, track_stock FROM products WHERE workspace_id = $1 AND id = $2 FOR UPDATE`,
		workspaceID, productID).Scan(&have, &tracked)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.StockMovement{}, ErrNotFound
	}
	if err != nil {
		return domain.StockMovement{}, fmt.Errorf("lock product: %w", err)
	}
	if !tracked {
		return domain.StockMovement{}, ErrStockNotTracked
	}
	// With the product locked, an earlier movement with this key is visible.
	// Checked before the stock limit: repeating a write-off of everything on
	// hand is still the same write-off.
	if key != "" {
		var priorProduct, priorChange, priorBalance int
		var priorReason, priorNote string
		err := tx.QueryRow(ctx, `
			SELECT product_id, change, balance, reason, note FROM stock_movements
			WHERE workspace_id = $1 AND request_key = $2`, workspaceID, key).
			Scan(&priorProduct, &priorChange, &priorBalance, &priorReason, &priorNote)
		switch {
		case err == nil:
			if priorProduct != productID || priorChange != change || priorReason != reason || priorNote != note {
				return domain.StockMovement{}, ErrFormKeyUsed
			}
			return domain.StockMovement{ProductID: productID, Change: change, Balance: priorBalance, Reason: reason, Note: note, UserEmail: by.Email}, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return domain.StockMovement{}, fmt.Errorf("read stock key: %w", err)
		}
	}
	if setTo != nil {
		change = *setTo - have
	}
	if change == 0 {
		return domain.StockMovement{ProductID: productID, Balance: have, Reason: reason}, nil
	}
	bal, err := moveStockKeyed(ctx, tx, workspaceID, productID, change, reason, note, 0, by, key)
	if err != nil {
		// The product lock orders repeats of one form, so a clash on the
		// key is another product's submit running at the same time.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "idx_stock_movements_request_key" {
			return domain.StockMovement{}, ErrFormKeyUsed
		}
		return domain.StockMovement{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.StockMovement{}, fmt.Errorf("commit: %w", err)
	}
	return domain.StockMovement{ProductID: productID, Change: change, Balance: bal, Reason: reason, Note: note, UserEmail: by.Email}, nil
}

func (r *productRepository) Movements(ctx context.Context, workspaceID, productID, limit int) ([]domain.StockMovement, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT m.id, m.product_id, m.change, m.balance, m.reason, m.note, COALESCE(m.order_id, 0), COALESCE(o.number, 0),
		       m.user_email, m.created_at
		FROM stock_movements m LEFT JOIN orders o ON o.id = m.order_id
		WHERE m.workspace_id = $1 AND m.product_id = $2
		ORDER BY m.id DESC LIMIT $3`, workspaceID, productID, limit)
	if err != nil {
		return nil, fmt.Errorf("list stock movements: %w", err)
	}
	defer rows.Close()
	var out []domain.StockMovement
	for rows.Next() {
		var m domain.StockMovement
		var number int
		if err := rows.Scan(&m.ID, &m.ProductID, &m.Change, &m.Balance, &m.Reason, &m.Note, &m.OrderID, &number, &m.UserEmail, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan stock movement: %w", err)
		}
		if number > 0 {
			m.OrderCode = domain.Order{Number: number}.Code()
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (r *productRepository) Events(ctx context.Context, workspaceID, productID, limit int) ([]domain.ProductEvent, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT summary, user_email, created_at FROM product_events
		WHERE workspace_id = $1 AND product_id = $2 ORDER BY id DESC LIMIT $3`, workspaceID, productID, limit)
	if err != nil {
		return nil, fmt.Errorf("list product events: %w", err)
	}
	defer rows.Close()
	var out []domain.ProductEvent
	for rows.Next() {
		var e domain.ProductEvent
		if err := rows.Scan(&e.Summary, &e.UserEmail, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan product event: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (r *productRepository) Sales(ctx context.Context, workspaceID, productID int, since time.Time) (domain.ProductSales, error) {
	var s domain.ProductSales
	err := r.repos.DB.QueryRow(ctx, `
		SELECT COALESCE(SUM(i.quantity * i.pack_units), 0)::int, COALESCE(SUM(i.line_total), 0)::float8,
		       COUNT(DISTINCT o.id)::int
		FROM order_items i JOIN orders o ON o.id = i.order_id
		WHERE o.workspace_id = $1 AND i.product_id = $2 AND o.status <> 'cancelled' AND o.order_date >= $3`,
		workspaceID, productID, since).Scan(&s.Units, &s.Revenue, &s.Orders)
	if err != nil {
		return s, fmt.Errorf("product sales: %w", err)
	}
	if err := r.salesProfit(ctx, workspaceID, productID, since, &s); err != nil {
		return s, err
	}
	return s, nil
}

// salesProfit fills the profit figures of s in integer cents. Sold lines
// come from fulfilled orders dated since, costed at the unit cost recorded on
// the line when it sold (never today's catalog cost). Revenue is the line's
// share of the order's net sales (total less tax), allocated across the lines
// exactly as the executive report's top products do, so an order-level
// discount reaches the product and the two reports agree. Returned lines are
// subtracted on the day of the return, as the profit report does: the share
// of the line's net revenue for the units returned (cumulative allocation, so
// several partial returns lose and invent no cent), and the cost recorded on
// the return (a restocked unit gives its cost back; a damaged unit does not).
// A made-to-order line sold before its dish had an estimate takes today's
// (lineCost). A line or return with no recorded cost counts as missing, and the profit is
// then unknown rather than guessed.
func (r *productRepository) salesProfit(ctx context.Context, workspaceID, productID int, since time.Time, s *domain.ProductSales) error {
	var revenue, cost int64
	var missing int
	// The window runs over every line of the order, so the product's share
	// of the order-level discount is the same whichever product is asked for.
	lineRows, err := r.repos.DB.Query(ctx, `
		SELECT id, quantity, pack_units, cum, line, net, subtotal, unit_cost, sold
		FROM (
			SELECT i.id, i.product_id, i.quantity, i.pack_units,
			       SUM((i.line_total*100)::bigint) OVER (PARTITION BY o.id ORDER BY i.id)::bigint AS cum,
			       (i.line_total*100)::bigint AS line,
			       ((o.total-o.tax)*100)::bigint AS net, (o.subtotal*100)::bigint AS subtotal,
			       ((`+lineCost+`)*100)::bigint AS unit_cost, o.order_date >= $3 AS sold
			FROM orders o JOIN order_items i ON i.order_id = o.id
			LEFT JOIN products p ON p.id = i.product_id AND p.workspace_id = o.workspace_id
			WHERE o.workspace_id = $1 AND o.status = 'fulfilled'
			  AND (o.order_date >= $3 OR EXISTS (
			    SELECT 1 FROM sale_reversals v WHERE v.order_id = o.id AND v.reversal_date >= $3))
		) l WHERE product_id = $2 ORDER BY id`, workspaceID, productID, since)
	if err != nil {
		return fmt.Errorf("product sold profit: %w", err)
	}
	defer lineRows.Close()
	netShare := map[int]int64{} // net revenue cents of each line, discounts included
	lineQty := map[int]int64{}
	for lineRows.Next() {
		var id, qty, pack int
		var cum, line, net, subtotal int64
		var unitCost *int64
		var sold bool
		if err := lineRows.Scan(&id, &qty, &pack, &cum, &line, &net, &subtotal, &unitCost, &sold); err != nil {
			return fmt.Errorf("scan product line: %w", err)
		}
		share := allocatedCents(net, cum, subtotal) - allocatedCents(net, cum-line, subtotal)
		netShare[id], lineQty[id] = share, int64(qty)
		if !sold {
			continue
		}
		revenue += share
		if unitCost == nil {
			missing++
		} else {
			cost += *unitCost * int64(qty) * int64(pack)
		}
	}
	if err := lineRows.Err(); err != nil {
		return fmt.Errorf("product sold profit: %w", err)
	}
	lineRows.Close()

	// Every return of a line that has one in the period, oldest first, so the
	// share of the line already returned before each one is known.
	rows, err := r.repos.DB.Query(ctx, `
		SELECT i.id, ri.quantity, COALESCE(ri.cost_cents, ((`+lineCost+`)*100)::bigint * ri.quantity * i.pack_units), r.reversal_date >= $3
		FROM order_items i JOIN orders o ON o.id = i.order_id
		LEFT JOIN products p ON p.id = i.product_id AND p.workspace_id = o.workspace_id
		JOIN sale_reversal_items ri ON ri.item_id = i.id
		JOIN sale_reversals r ON r.id = ri.reversal_id
		WHERE o.workspace_id = $1 AND i.product_id = $2 AND o.status = 'fulfilled'
		  AND EXISTS (SELECT 1 FROM sale_reversal_items x JOIN sale_reversals y ON y.id = x.reversal_id
		              WHERE x.item_id = i.id AND y.reversal_date >= $3)
		ORDER BY i.id, r.id`, workspaceID, productID, since)
	if err != nil {
		return fmt.Errorf("product returns: %w", err)
	}
	defer rows.Close()
	var returnedRevenue, returnedCost int64
	lastItem, before := -1, int64(0)
	for rows.Next() {
		var item, qty int
		var returnCost *int64
		var inPeriod bool
		if err := rows.Scan(&item, &qty, &returnCost, &inPeriod); err != nil {
			return fmt.Errorf("scan product return: %w", err)
		}
		if item != lastItem {
			lastItem, before = item, 0
		}
		after := before + int64(qty)
		if inPeriod {
			returnedRevenue += allocatedCents(netShare[item], after, lineQty[item]) - allocatedCents(netShare[item], before, lineQty[item])
			if returnCost == nil {
				missing++
			} else {
				returnedCost += *returnCost
			}
		}
		before = after
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("product returns: %w", err)
	}
	s.RevenueCents = revenue - returnedRevenue
	s.CostCents = cost - returnedCost
	s.ProfitCents = s.RevenueCents - s.CostCents
	s.MissingCost = missing
	return nil
}
