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
	Create(ctx context.Context, product domain.Product) (domain.Product, error)

	// List returns a workspace's products ordered by name.
	List(ctx context.Context, workspaceID int) ([]domain.Product, error)

	// SetImage stores (or replaces) a product's picture. It returns
	// ErrNotFound when the product is not in img.WorkspaceID.
	SetImage(ctx context.Context, img domain.ProductImage) (domain.ProductImage, error)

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

func (r *productRepository) Create(
	ctx context.Context,
	p domain.Product,
) (domain.Product, error) {

	query := `
		INSERT INTO products (
			workspace_id,
			sku,
			name,
			description,
			category,
			unit,
			price,
			cost,
			stock_quantity,
			reorder_level,
			status
		)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		RETURNING id, created_at, updated_at;
	`

	err := r.repos.DB.QueryRow(
		ctx,
		query,
		p.WorkspaceID,
		p.SKU,
		p.Name,
		p.Description,
		p.Category,
		p.Unit,
		p.Price,
		p.Cost,
		p.StockQuantity,
		p.ReorderLevel,
		p.Status,
	).Scan(
		&p.ID,
		&p.CreatedAt,
		&p.UpdatedAt,
	)

	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return domain.Product{}, ErrDuplicate
		}
		return domain.Product{}, fmt.Errorf("create product: %w", err)
	}

	return p, nil
}

func (r *productRepository) List(ctx context.Context, workspaceID int) ([]domain.Product, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT p.id, p.workspace_id, p.sku, p.name, p.description, p.category,
		       p.unit, p.price::float8, p.cost::float8, p.stock_quantity, p.reorder_level,
		       p.status, i.updated_at, p.created_at, p.updated_at
		FROM products p
		LEFT JOIN product_images i ON i.product_id = p.id
		WHERE p.workspace_id = $1
		ORDER BY lower(p.name), p.id
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list products: %w", err)
	}
	defer rows.Close()

	var out []domain.Product
	for rows.Next() {
		var p domain.Product
		if err := rows.Scan(
			&p.ID, &p.WorkspaceID, &p.SKU, &p.Name, &p.Description, &p.Category,
			&p.Unit, &p.Price, &p.Cost, &p.StockQuantity, &p.ReorderLevel,
			&p.Status, &p.ImageUpdatedAt, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan product: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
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
