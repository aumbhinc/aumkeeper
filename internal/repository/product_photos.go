package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/domain"
)

// AddImage stores the picture of a product that has none. It returns
// ErrDuplicate, and changes nothing, when the product already has one, and
// ErrNotFound when the product is not in img.WorkspaceID. The one insert
// decides, so two uploads at once can't overwrite each other.
func (r *productRepository) AddImage(ctx context.Context, img domain.ProductImage) (domain.ProductImage, error) {
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO product_images (product_id, workspace_id, content_type, data, width, height, thumb)
		SELECT id, workspace_id, $3, $4, $5, $6, $7
		FROM products WHERE id = $1 AND workspace_id = $2
		ON CONFLICT (product_id) DO NOTHING
		RETURNING updated_at
	`, img.ProductID, img.WorkspaceID, img.ContentType, img.Data, img.Width, img.Height, img.Thumb).Scan(&img.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		var found bool
		if err := r.repos.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products WHERE id = $1 AND workspace_id = $2)`,
			img.ProductID, img.WorkspaceID).Scan(&found); err != nil {
			return domain.ProductImage{}, fmt.Errorf("add product image: %w", err)
		}
		if found {
			return domain.ProductImage{}, ErrDuplicate
		}
		return domain.ProductImage{}, ErrNotFound
	}
	if err != nil {
		return domain.ProductImage{}, fmt.Errorf("add product image: %w", err)
	}
	return img, nil
}
