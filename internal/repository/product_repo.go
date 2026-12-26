package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type ProductRepository interface {
	// Create stores a new product with its barcodes and records its
	// starting stock and its creation in the history. *ErrCodeTaken (or
	// ErrDuplicate) when its SKU or a barcode is already used. When
	// product.RequestKey already added a product in the workspace, that
	// product is returned as it is now and nothing is added.
	Create(ctx context.Context, product domain.Product, by domain.User) (domain.Product, error)

	// ByRequestKeys maps each of the keys that already added a product in
	// the workspace to that product's ID.
	ByRequestKeys(ctx context.Context, workspaceID int, keys []string) (map[string]int, error)

	// List returns a workspace's products ordered by name, with barcodes,
	// packs and price tiers.
	List(ctx context.Context, workspaceID int) ([]domain.Product, error)

	// Search returns the page of products q asks for, and how many match in
	// all (0 when the page itself is empty).
	Search(ctx context.Context, workspaceID int, q ProductQuery) ([]domain.Product, int, error)
	// Totals counts and values the whole catalog.
	Totals(ctx context.Context, workspaceID int) (ProductTotals, error)
	// Categories lists the catalog's categories (forSale: of active products).
	Categories(ctx context.Context, workspaceID int, forSale bool) ([]string, error)

	// Get returns one product with its barcodes, packs and tiers.
	Get(ctx context.Context, workspaceID, id int) (domain.Product, error)

	// SetSoldOut takes a made-to-order product off sale for now, or puts it
	// back. ErrNotFound when it isn't a made-to-order product of the workspace.
	SetSoldOut(ctx context.Context, workspaceID, id int, soldOut bool, by domain.User) error

	// Lookup says what a SKU or barcode means in the workspace.
	Lookup(ctx context.Context, workspaceID int, code string) (CodeOwner, bool, error)

	// Update saves a product's details, prices and barcodes if it hasn't
	// changed since version (its UpdatedAt when loaded), else
	// ErrEditConflict. changes are logged in its history. Stock is not
	// changed here: see AdjustStock.
	Update(ctx context.Context, p domain.Product, version time.Time, by domain.User, changes []string) (domain.Product, error)

	// SavePack adds (pk.ID 0) or changes a pack size. ErrDuplicate for a
	// second pack with the same number of units; *ErrCodeTaken.
	SavePack(ctx context.Context, workspaceID, productID int, pk domain.Pack, by domain.User, summary string) (domain.Pack, error)
	// DeletePack removes a pack size. Past orders keep its name and size.
	DeletePack(ctx context.Context, workspaceID, productID, packID int, by domain.User, summary string) error
	// SetTiers replaces the quantity prices of a product (packID 0) or pack.
	SetTiers(ctx context.Context, workspaceID, productID, packID int, tiers []domain.PriceTier, by domain.User, summary string) error

	// AdjustStock changes stock by change, or to *setTo when set, and
	// records why. *ErrStockBelowZero when it would go below zero.
	AdjustStock(ctx context.Context, workspaceID, productID int, change int, setTo *int, reason, note string, by domain.User) (domain.StockMovement, error)
	// AdjustStockOnce is AdjustStock by change for a submitted form: an
	// exact repeat of key returns the first movement and changes nothing.
	// ErrFormKeyUsed when the key recorded different values, ErrFormKey
	// when it is malformed.
	AdjustStockOnce(ctx context.Context, workspaceID, productID int, change int, key, reason, note string, by domain.User) (domain.StockMovement, error)
	// SetStockOnce sets stock to total for a submitted form: an exact
	// repeat of key returns the first movement and changes nothing, and
	// *ErrStockMoved when the product changed since version (its UpdatedAt
	// when the form was shown; zero means unknown).
	SetStockOnce(ctx context.Context, workspaceID, productID, total int, key string, version time.Time, reason, note string, by domain.User) (domain.StockMovement, error)
	// Movements is a product's stock history, newest first.
	Movements(ctx context.Context, workspaceID, productID, limit int) ([]domain.StockMovement, error)
	// Events is a product's change history, newest first.
	Events(ctx context.Context, workspaceID, productID, limit int) ([]domain.ProductEvent, error)
	// Sales sums a product's sales on orders dated since (not cancelled).
	Sales(ctx context.Context, workspaceID, productID int, since time.Time) (domain.ProductSales, error)

	// SetImage stores (or replaces) a product's picture. It returns
	// ErrNotFound when the product is not in img.WorkspaceID.
	SetImage(ctx context.Context, img domain.ProductImage) (domain.ProductImage, error)

	// AddImage stores a picture only when the product has none: see
	// product_photos.go.
	AddImage(ctx context.Context, img domain.ProductImage) (domain.ProductImage, error)

	// Image returns a product's picture, or ErrNotFound.
	Image(ctx context.Context, workspaceID, productID int) (domain.ProductImage, error)

	// DeleteImage removes a product's picture, or returns ErrNotFound.
	DeleteImage(ctx context.Context, workspaceID, productID int) error

	// Thumb returns a product picture's thumbnail (nil when not made yet)
	// and when the picture was saved, or ErrNotFound with no picture.
	Thumb(ctx context.Context, workspaceID, productID int) ([]byte, time.Time, error)

	// SetThumb stores the thumbnail of the picture saved at savedAt. It
	// does nothing if the picture has been replaced since.
	SetThumb(ctx context.Context, workspaceID, productID int, savedAt time.Time, thumb []byte) error
}

type productRepository struct {
	repos *Repositories
}

func NewProductRepository(r *Repositories) ProductRepository {
	return &productRepository{repos: r}
}

// productColumns and productDest read a product row (joined to its
// picture as i) in a query whose $1 is the workspace.
var productColumns = `p.id, p.workspace_id, p.sku, p.name, p.brand, p.description, p.category,
	p.unit, p.price::float8, p.wholesale_price::float8, p.cost::float8, p.stock_quantity, p.reorder_level, NOT p.track_stock, p.sold_out AND NOT p.track_stock,
	p.status, i.updated_at, p.created_at, p.updated_at,
    COALESCE(f.name,''), p.variant, p.manufacturer, p.part_number, p.attributes, w.currency, COALESCE(p.tax_category_id, 0), ` + neverCounted("$1")

func productDest(p *domain.Product) []any {
	return []any{&p.ID, &p.WorkspaceID, &p.SKU, &p.Name, &p.Brand, &p.Description, &p.Category,
		&p.Unit, &p.Price, &p.WholesalePrice, &p.Cost, &p.StockQuantity, &p.ReorderLevel, &p.MadeToOrder, &p.SoldOut,
		&p.Status, &p.ImageUpdatedAt, &p.CreatedAt, &p.UpdatedAt, &p.Family, &p.Variant, &p.Manufacturer, &p.PartNumber, &p.Attributes, &p.Currency, &p.TaxCategoryID, &p.NotCounted}
}

func (r *productRepository) Create(ctx context.Context, p domain.Product, by domain.User) (domain.Product, error) {
	if p.RequestKey == "" {
		return r.create(ctx, p, by)
	}
	// Look first: a repeat must still find its product after an edit, and
	// must not be told that its own SKU or barcode is taken.
	if prior, err := r.byRequestKey(ctx, p); !errors.Is(err, ErrNotFound) {
		return prior, err
	}
	created, err := r.create(ctx, p, by)
	if err != nil {
		// A second submit running at the same time waits on a unique index
		// (its key, SKU, barcode or variant) and is refused once the first
		// one commits: return the first one's product.
		if prior, lookupErr := r.byRequestKey(ctx, p); lookupErr == nil {
			return prior, nil
		}
	}
	return created, err
}

// byRequestKey returns the product that p's key already added in its
// workspace, or ErrNotFound.
func (r *productRepository) byRequestKey(ctx context.Context, p domain.Product) (domain.Product, error) {
	made, err := r.ByRequestKeys(ctx, p.WorkspaceID, []string{p.RequestKey})
	if err != nil {
		return domain.Product{}, err
	}
	id, ok := made[p.RequestKey]
	if !ok {
		return domain.Product{}, ErrNotFound
	}
	return r.Get(ctx, p.WorkspaceID, id)
}

func (r *productRepository) ByRequestKeys(ctx context.Context, workspaceID int, keys []string) (map[string]int, error) {
	rows, err := r.repos.DB.Query(ctx,
		`SELECT request_key, id FROM products WHERE workspace_id = $1 AND request_key = ANY($2)`, workspaceID, keys)
	if err != nil {
		return nil, fmt.Errorf("read product keys: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var key string
		var id int
		if err := rows.Scan(&key, &id); err != nil {
			return nil, fmt.Errorf("scan product key: %w", err)
		}
		out[key] = id
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read product keys: %w", err)
	}
	return out, nil
}

func (r *productRepository) create(ctx context.Context, p domain.Product, by domain.User) (domain.Product, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return domain.Product{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)

	if err := checkCodesFree(ctx, tx, p.WorkspaceID, 0, 0, append([]string{p.SKU}, p.Barcodes...)); err != nil {
		return domain.Product{}, err
	}
	if err := productTaxCategory(ctx, tx, p); err != nil {
		return domain.Product{}, err
	}
	familyID, err := resolveFamily(ctx, tx, &p)
	if err != nil {
		return domain.Product{}, err
	}
	if p.MadeToOrder {
		p.StockQuantity = 0 // nothing is counted, so there is no opening stock (#1158)
	}
	// Stock starts at 0 and the starting amount is recorded as a movement.
	err = tx.QueryRow(ctx, `
		INSERT INTO products (workspace_id, sku, name, brand, description, category, unit,
		                      price, wholesale_price, cost, stock_quantity, reorder_level, status,family_id,variant,manufacturer,part_number,attributes,request_key,tax_category_id,track_stock)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,0,$11,$12,NULLIF($13::bigint,0),$14,$15,$16,$17,NULLIF($18,''),NULLIF($19::bigint,0),NOT $20::boolean)
		RETURNING id, created_at`,
		p.WorkspaceID, p.SKU, p.Name, p.Brand, p.Description, p.Category, p.Unit,
		p.Price, p.WholesalePrice, p.Cost, p.ReorderLevel, p.Status, familyID, p.Variant, p.Manufacturer, p.PartNumber, p.Attributes, p.RequestKey, p.TaxCategoryID, p.MadeToOrder,
	).Scan(&p.ID, &p.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			if pgErr.ConstraintName == "product_variant_unique" {
				return domain.Product{}, ErrVariantTaken
			}
			return domain.Product{}, ErrDuplicate
		}
		return domain.Product{}, fmt.Errorf("create product: %w", err)
	}
	if err := replaceCodes(ctx, tx, p.WorkspaceID, p.ID, 0, "", p.Barcodes); err != nil {
		return domain.Product{}, err
	}
	if _, err := moveStock(ctx, tx, p.WorkspaceID, p.ID, p.StockQuantity, domain.StockOpening, "", 0, by); err != nil {
		return domain.Product{}, err
	}
	p.NotCounted = !p.MadeToOrder && p.StockQuantity == 0 && !p.CountedZero
	if p.StockQuantity == 0 && p.CountedZero {
		if err := countZero(ctx, tx, p.WorkspaceID, p.ID, "Added with 0 in stock", by); err != nil {
			return domain.Product{}, err
		}
	}
	if err := logEvents(ctx, tx, p.WorkspaceID, p.ID, by, "Added the product"); err != nil {
		return domain.Product{}, err
	}
	if err := tx.QueryRow(ctx, `SELECT updated_at FROM products WHERE id = $1`, p.ID).Scan(&p.UpdatedAt); err != nil {
		return domain.Product{}, fmt.Errorf("read product: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Product{}, fmt.Errorf("commit: %w", err)
	}
	return p, nil
}

func (r *productRepository) List(ctx context.Context, workspaceID int) ([]domain.Product, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT `+productColumns+`
		FROM products p
		JOIN workspaces w ON w.id = p.workspace_id
		LEFT JOIN product_images i ON i.product_id = p.id
        LEFT JOIN product_families f ON f.workspace_id=p.workspace_id AND f.id=p.family_id
		WHERE p.workspace_id = $1
		ORDER BY lower(p.name), p.id
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list products: %w", err)
	}
	var out []domain.Product
	for rows.Next() {
		var p domain.Product
		if err := rows.Scan(productDest(&p)...); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan product: %w", err)
		}
		out = append(out, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, loadCatalogExtras(ctx, r.repos.DB, workspaceID, out)
}

func (r *productRepository) SetImage(ctx context.Context, img domain.ProductImage) (domain.ProductImage, error) {
	// The SELECT only finds the product inside the workspace, so a
	// picture can never be attached to another workspace's product.
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO product_images (product_id, workspace_id, content_type, data, width, height, thumb)
		SELECT id, workspace_id, $3, $4, $5, $6, $7
		FROM products WHERE id = $1 AND workspace_id = $2
		ON CONFLICT (product_id) DO UPDATE SET
			content_type = EXCLUDED.content_type,
			data = EXCLUDED.data,
			width = EXCLUDED.width,
			height = EXCLUDED.height,
			thumb = EXCLUDED.thumb,
			updated_at = NOW()
		RETURNING updated_at
	`, img.ProductID, img.WorkspaceID, img.ContentType, img.Data, img.Width, img.Height, img.Thumb).Scan(&img.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ProductImage{}, ErrNotFound
	}
	if err != nil {
		return domain.ProductImage{}, fmt.Errorf("set product image: %w", err)
	}
	return img, nil
}

func (r *productRepository) Image(ctx context.Context, workspaceID, productID int) (domain.ProductImage, error) {
	img := domain.ProductImage{ProductID: productID, WorkspaceID: workspaceID}
	err := r.repos.DB.QueryRow(ctx, `
		SELECT content_type, data, width, height, updated_at
		FROM product_images
		WHERE product_id = $1 AND workspace_id = $2
	`, productID, workspaceID).Scan(&img.ContentType, &img.Data, &img.Width, &img.Height, &img.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ProductImage{}, ErrNotFound
	}
	if err != nil {
		return domain.ProductImage{}, fmt.Errorf("get product image: %w", err)
	}
	return img, nil
}

func (r *productRepository) DeleteImage(ctx context.Context, workspaceID, productID int) error {
	tag, err := r.repos.DB.Exec(ctx,
		`DELETE FROM product_images WHERE product_id = $1 AND workspace_id = $2`, productID, workspaceID)
	if err != nil {
		return fmt.Errorf("delete product image: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *productRepository) Thumb(ctx context.Context, workspaceID, productID int) ([]byte, time.Time, error) {
	var thumb []byte
	var savedAt time.Time
	err := r.repos.DB.QueryRow(ctx, `
		SELECT thumb, updated_at FROM product_images
		WHERE product_id = $1 AND workspace_id = $2
	`, productID, workspaceID).Scan(&thumb, &savedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, time.Time{}, ErrNotFound
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("get product thumb: %w", err)
	}
	return thumb, savedAt, nil
}

func (r *productRepository) SetThumb(ctx context.Context, workspaceID, productID int, savedAt time.Time, thumb []byte) error {
	_, err := r.repos.DB.Exec(ctx, `
		UPDATE product_images SET thumb = $4
		WHERE product_id = $1 AND workspace_id = $2 AND updated_at = $3
	`, productID, workspaceID, savedAt, thumb)
	if err != nil {
		return fmt.Errorf("set product thumb: %w", err)
	}
	return nil
}

var ErrVariantTaken = errors.New("this variant already exists in the product family")

// Resolve inside the product transaction so failed saves leave no new family.
func resolveFamily(ctx context.Context, tx pgx.Tx, p *domain.Product) (int64, error) {
	if p.Attributes == nil {
		p.Attributes = map[string]string{}
	}
	if p.Family == "" {
		return 0, nil
	}
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO product_families(workspace_id,name) VALUES ($1,$2)
 ON CONFLICT(workspace_id,lower(name)) DO NOTHING RETURNING id`, p.WorkspaceID, p.Family).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `SELECT id,name FROM product_families WHERE workspace_id=$1 AND lower(name)=lower($2)`, p.WorkspaceID, p.Family).Scan(&id, &p.Family)
	}
	return id, err
}
