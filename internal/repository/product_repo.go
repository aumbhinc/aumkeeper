package repository

import (
	"context"
	"errors"
	"fmt"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgconn"
)

type ProductRepository interface {
	Create(ctx context.Context, product domain.Product) (domain.Product, error)

	// List returns a workspace's products ordered by name.
	List(ctx context.Context, workspaceID int) ([]domain.Product, error)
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
		SELECT id, workspace_id, sku, name, description, category,
		       unit, price::float8, cost::float8, stock_quantity, reorder_level,
		       status, created_at, updated_at
		FROM products
		WHERE workspace_id = $1
		ORDER BY lower(name), id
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
			&p.Status, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan product: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
