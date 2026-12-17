package repository

import (
	"context"
	"errors"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// The Store Studio hero picture (#925) is part of the draft: it is stored
// apart from the live banner and never changes what customers see until the
// draft is published. Every function takes the workspace from the caller's
// session. Callers check the picture with services.CheckProductImage first.

// SaveStudioHeroImage stores image as workspaceID's draft hero picture,
// replacing an earlier one. A workspace without a storefront is
// pgx.ErrNoRows. The live store is not changed.
func SaveStudioHeroImage(ctx context.Context, db CommerceDB, workspaceID int, image domain.ProductImage) error {
	if workspaceID <= 0 {
		return pgx.ErrNoRows
	}
	tag, err := db.Exec(ctx, `
		INSERT INTO storefront_studio_hero_images (workspace_id, content_type, image_data, updated_at)
		SELECT workspace_id, $2, $3, now() FROM storefronts WHERE workspace_id = $1
		ON CONFLICT (workspace_id) DO UPDATE
		SET content_type = EXCLUDED.content_type, image_data = EXCLUDED.image_data, updated_at = now()`,
		workspaceID, image.ContentType, image.Data)
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

// RemoveStudioHeroImage deletes workspaceID's draft hero picture. The live
// banner is not changed; use the draft's "hide banner" choice for that.
func RemoveStudioHeroImage(ctx context.Context, db CommerceDB, workspaceID int) error {
	if workspaceID <= 0 {
		return errors.New("invalid store draft request")
	}
	_, err := db.Exec(ctx, `DELETE FROM storefront_studio_hero_images WHERE workspace_id = $1`, workspaceID)
	return err
}

// StudioHeroImage returns workspaceID's draft hero picture, or
// pgx.ErrNoRows when there is none.
func StudioHeroImage(ctx context.Context, db StorefrontQueryer, workspaceID int) (data []byte, contentType string, err error) {
	if workspaceID <= 0 {
		return nil, "", pgx.ErrNoRows
	}
	err = db.QueryRow(ctx, `SELECT image_data, content_type FROM storefront_studio_hero_images WHERE workspace_id = $1`,
		workspaceID).Scan(&data, &contentType)
	return
}

// HasStudioHeroImage reports whether workspaceID has a draft hero picture.
func HasStudioHeroImage(ctx context.Context, db StorefrontQueryer, workspaceID int) (bool, error) {
	if workspaceID <= 0 {
		return false, nil
	}
	var has bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM storefront_studio_hero_images WHERE workspace_id = $1)`, workspaceID).Scan(&has)
	return has, err
}

// publishStudioHeroImage, inside the publish transaction, makes the draft
// hero picture the live banner and clears the draft copy. Without a draft
// picture it does nothing. The live banner is shared by all published
// versions: restoring an older version does not bring back an older picture.
func publishStudioHeroImage(ctx context.Context, tx pgx.Tx, workspaceID int) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO storefront_brand_images (workspace_id, kind, content_type, image_data)
		SELECT workspace_id, 'banner', content_type, image_data FROM storefront_studio_hero_images WHERE workspace_id = $1
		ON CONFLICT (workspace_id, kind) DO UPDATE
		SET content_type = EXCLUDED.content_type, image_data = EXCLUDED.image_data`, workspaceID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM storefront_studio_hero_images WHERE workspace_id = $1`, workspaceID)
	return err
}
