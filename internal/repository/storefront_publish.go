package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Publishing Store Studio drafts (#932), the version history (#933) and
// rollback (#934). Each runs in one transaction that locks the storefront
// row, so two publishes or a publish and a rollback cannot interleave. Only
// storefronts.theme changes: names, contact details, pickup settings,
// products, prices, stock and orders are never touched (#935).

// ErrNoStudioDraft means there is no saved draft to publish.
var ErrNoStudioDraft = errors.New("there is no store draft to publish")

// StoreVersion is one published look.
type StoreVersion struct {
	Version      int
	Theme        domain.StoreTheme
	Source       string // "draft" or "rollback"
	RestoredFrom int    // for a rollback, the version it restored
	PublishedBy  int
	PublishedAt  time.Time
}

// MaxStoreVersionsListed bounds StoreVersions.
const MaxStoreVersionsListed = 50

// PublishStudioDraft makes workspaceID's draft the live look. revision is
// the draft revision the owner reviewed: if the draft changed after they
// saw it (another person or Aum saved), nothing is published and
// ErrStudioDraftConflict is returned, so what goes live is exactly what
// was approved. The caller must have checked that actor may publish
// (owners and admins; specialists and Aum never reach here).
func PublishStudioDraft(ctx context.Context, db txBeginner, workspaceID int, actor domain.User, revision int) (StoreVersion, error) {
	if workspaceID <= 0 || actor.ID <= 0 || revision <= 0 {
		return StoreVersion{}, errors.New("invalid store publish request")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return StoreVersion{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockStorefrontRow(ctx, tx, workspaceID); err != nil {
		return StoreVersion{}, err
	}
	var raw []byte
	var current int
	err = tx.QueryRow(ctx, `SELECT theme, revision FROM storefront_studio_drafts WHERE workspace_id = $1 FOR UPDATE`, workspaceID).Scan(&raw, &current)
	if errors.Is(err, pgx.ErrNoRows) {
		return StoreVersion{}, ErrNoStudioDraft
	}
	if err != nil {
		return StoreVersion{}, err
	}
	if current != revision {
		return StoreVersion{}, ErrStudioDraftConflict
	}
	theme, err := domain.DecodeStoreTheme(raw)
	if err != nil {
		return StoreVersion{}, err
	}
	v, err := setLiveTheme(ctx, tx, workspaceID, actor, theme, "draft", 0)
	if err != nil {
		return StoreVersion{}, err
	}
	if err := publishStudioHeroImage(ctx, tx, workspaceID); err != nil {
		return StoreVersion{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM storefront_studio_drafts WHERE workspace_id = $1`, workspaceID); err != nil {
		return StoreVersion{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return StoreVersion{}, err
	}
	return v, nil
}

// RollbackStorefront makes an earlier published version live again, as a
// new version. A draft in progress is kept. An unknown version (or one of
// another workspace) is pgx.ErrNoRows.
func RollbackStorefront(ctx context.Context, db txBeginner, workspaceID int, actor domain.User, version int) (StoreVersion, error) {
	if workspaceID <= 0 || actor.ID <= 0 || version <= 0 {
		return StoreVersion{}, errors.New("invalid store rollback request")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return StoreVersion{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockStorefrontRow(ctx, tx, workspaceID); err != nil {
		return StoreVersion{}, err
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT theme FROM storefront_versions WHERE workspace_id = $1 AND version = $2`, workspaceID, version).Scan(&raw); err != nil {
		return StoreVersion{}, err
	}
	theme, err := domain.DecodeStoreTheme(raw)
	if err != nil {
		return StoreVersion{}, err
	}
	v, err := setLiveTheme(ctx, tx, workspaceID, actor, theme, "rollback", version)
	if err != nil {
		return StoreVersion{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return StoreVersion{}, err
	}
	return v, nil
}

// setLiveTheme records a new version, copies it to storefronts.theme and
// writes the audit entry. The storefront row must be locked.
func setLiveTheme(ctx context.Context, tx pgx.Tx, workspaceID int, actor domain.User, theme domain.StoreTheme, source string, restoredFrom int) (StoreVersion, error) {
	raw, err := marshalTheme(theme)
	if err != nil {
		return StoreVersion{}, err
	}
	var restored *int
	if restoredFrom > 0 {
		restored = &restoredFrom
	}
	v := StoreVersion{Theme: theme, Source: source, RestoredFrom: restoredFrom, PublishedBy: actor.ID}
	if err := tx.QueryRow(ctx, `
		INSERT INTO storefront_versions (workspace_id, version, theme, source, restored_from, published_by)
		SELECT $1, COALESCE(MAX(version), 0) + 1, $2, $3, $4, $5 FROM storefront_versions WHERE workspace_id = $1
		RETURNING version, published_at`, workspaceID, raw, source, restored, actor.ID).Scan(&v.Version, &v.PublishedAt); err != nil {
		return StoreVersion{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE storefronts SET theme = $2, updated_at = now() WHERE workspace_id = $1`, workspaceID, raw); err != nil {
		return StoreVersion{}, err
	}
	field := fmt.Sprintf("published design version %d", v.Version)
	if source == "rollback" {
		field = fmt.Sprintf("restored design version %d as version %d", restoredFrom, v.Version)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO audit_events (workspace_id, actor_user_id, actor_label, subject, subject_id, action, fields)
		VALUES ($1, $2, $3, 'online store design', $1, 'update', ARRAY[$4::text])`, workspaceID, actor.ID, actor.Email, field); err != nil {
		return StoreVersion{}, fmt.Errorf("audit store design: %w", err)
	}
	return v, nil
}

// StoreVersions lists workspaceID's published looks, newest first.
func StoreVersions(ctx context.Context, db CommerceDB, workspaceID int) ([]StoreVersion, error) {
	if workspaceID <= 0 {
		return nil, errors.New("invalid store versions request")
	}
	rows, err := db.Query(ctx, `
		SELECT version, theme, source, COALESCE(restored_from, 0), COALESCE(published_by, 0), published_at
		FROM storefront_versions WHERE workspace_id = $1 ORDER BY version DESC LIMIT $2`, workspaceID, MaxStoreVersionsListed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoreVersion
	for rows.Next() {
		var v StoreVersion
		var raw []byte
		var by int64
		if err := rows.Scan(&v.Version, &raw, &v.Source, &v.RestoredFrom, &by, &v.PublishedAt); err != nil {
			return nil, err
		}
		v.PublishedBy = int(by)
		// A version that no longer validates is listed with the default
		// look; RollbackStorefront refuses to restore it.
		v.Theme, _ = domain.DecodeStoreTheme(raw)
		out = append(out, v)
	}
	return out, rows.Err()
}
