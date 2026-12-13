package repository

import (
	"context"

	"aumkeeper/internal/domain"
	"github.com/jackc/pgx/v5"
)

func SaveStorefrontBrand(ctx context.Context, db CommerceDB, workspaceID int, kind string, image domain.ProductImage) error {
	tag, err := db.Exec(ctx, `
		INSERT INTO storefront_brand_images (workspace_id, kind, content_type, image_data)
		SELECT workspace_id, $2, $3, $4 FROM storefronts WHERE workspace_id = $1
		ON CONFLICT (workspace_id, kind) DO UPDATE
		SET content_type = EXCLUDED.content_type, image_data = EXCLUDED.image_data
	`, workspaceID, kind, image.ContentType, image.Data)
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

func RemoveStorefrontBrand(ctx context.Context, db CommerceDB, workspaceID int, kind string) error {
	_, err := db.Exec(ctx, `DELETE FROM storefront_brand_images WHERE workspace_id=$1 AND kind=$2`, workspaceID, kind)
	return err
}

func PublicStorefrontBrand(ctx context.Context, db StorefrontQueryer, slug, kind string) (data []byte, contentType string, err error) {
	err = db.QueryRow(ctx, `
		SELECT i.image_data, i.content_type
		FROM storefront_brand_images i JOIN storefronts s USING (workspace_id)
		WHERE s.slug=$1 AND s.enabled AND i.kind=$2`, slug, kind).Scan(&data, &contentType)
	return
}

func PreviewStorefrontBrand(ctx context.Context, db StorefrontQueryer, workspaceID int, kind string) (data []byte, contentType string, err error) {
	err = db.QueryRow(ctx, `SELECT image_data, content_type FROM storefront_brand_images
		WHERE workspace_id=$1 AND kind=$2`, workspaceID, kind).Scan(&data, &contentType)
	return
}
