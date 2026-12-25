package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Store Studio drafts (#921, #922). Each storefront has at most one draft.
// Saving a draft never touches storefronts, so customers keep seeing the
// published theme until the owner approves the draft (D05b, #932). Every
// function takes the workspace from the caller's session; nothing here
// resolves a store by slug or by an ID from a request.

// ErrStudioDraftConflict means the draft changed since the editor loaded
// it: someone else (a person or Aum) saved first. Reload and try again.
var ErrStudioDraftConflict = errors.New("the store draft was changed by someone else; reload it")

// StudioDraft is an owner's unpublished storefront theme.
type StudioDraft struct {
	WorkspaceID int
	Theme       domain.StoreTheme
	// Revision is 0 when no draft is saved yet: Theme is then a copy of
	// the live theme to start from.
	Revision  int
	UpdatedBy int
	UpdatedAt time.Time
	// Changed reports whether the draft differs from the live theme.
	Changed bool
}

// LoadStudioDraft returns workspaceID's draft, or a fresh one copied from
// the live theme. A workspace without a storefront gets pgx.ErrNoRows.
func LoadStudioDraft(ctx context.Context, db StorefrontQueryer, workspaceID int) (StudioDraft, error) {
	if workspaceID <= 0 {
		return StudioDraft{}, pgx.ErrNoRows
	}
	var live []byte
	var draft []byte
	var revision int
	var updatedBy *int64
	var updatedAt *time.Time
	err := db.QueryRow(ctx, `
		SELECT s.theme, d.theme, COALESCE(d.revision, 0), d.updated_by, d.updated_at
		FROM storefronts s
		LEFT JOIN storefront_studio_drafts d ON d.workspace_id = s.workspace_id
		WHERE s.workspace_id = $1`, workspaceID).Scan(&live, &draft, &revision, &updatedBy, &updatedAt)
	if err != nil {
		return StudioDraft{}, err
	}
	liveTheme, _ := domain.DecodeStoreTheme(live)
	d := StudioDraft{WorkspaceID: workspaceID, Theme: liveTheme, Revision: revision}
	if revision > 0 {
		t, err := domain.DecodeStoreTheme(draft)
		if err != nil {
			return StudioDraft{}, err
		}
		d.Theme = t
		if updatedBy != nil {
			d.UpdatedBy = int(*updatedBy)
		}
		if updatedAt != nil {
			d.UpdatedAt = *updatedAt
		}
	}
	d.Changed = !d.Theme.Equal(liveTheme)
	return d, nil
}

// SaveStudioDraft validates theme and stores it as workspaceID's draft.
// baseRevision is the Revision the editor loaded (0 for a first save); if
// the draft has moved on since, nothing is saved and ErrStudioDraftConflict
// is returned. The live storefront is not changed.
func SaveStudioDraft(ctx context.Context, db StorefrontQueryer, workspaceID int, actor domain.User, theme domain.StoreTheme, baseRevision int) (StudioDraft, error) {
	if workspaceID <= 0 || baseRevision < 0 {
		return StudioDraft{}, errors.New("invalid store draft request")
	}
	raw, err := marshalTheme(theme)
	if err != nil {
		return StudioDraft{}, err
	}
	var by *int64
	if actor.ID > 0 {
		v := int64(actor.ID)
		by = &v
	}
	var revision int
	if baseRevision == 0 {
		// First save: only for a storefront of this workspace, and only
		// if no one else saved a draft in the meantime.
		err = db.QueryRow(ctx, `
			INSERT INTO storefront_studio_drafts (workspace_id, theme, revision, updated_by, updated_at)
			SELECT s.workspace_id, $2, s.last_studio_revision + 1, $3, now() FROM storefronts s WHERE s.workspace_id = $1
			ON CONFLICT (workspace_id) DO NOTHING
			RETURNING revision`, workspaceID, raw, by).Scan(&revision)
	} else {
		err = db.QueryRow(ctx, `
			UPDATE storefront_studio_drafts
			SET theme = $2, revision = revision + 1, updated_by = $3, updated_at = now()
			WHERE workspace_id = $1 AND revision = $4
			RETURNING revision`, workspaceID, raw, by, baseRevision).Scan(&revision)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if _, serr := OwnerStorefront(ctx, db, workspaceID); errors.Is(serr, pgx.ErrNoRows) {
			return StudioDraft{}, pgx.ErrNoRows
		}
		return StudioDraft{}, ErrStudioDraftConflict
	}
	if err != nil {
		return StudioDraft{}, err
	}
	return LoadStudioDraft(ctx, db, workspaceID)
}

// DiscardStudioDraft deletes workspaceID's draft; the live store is
// unchanged. Discarding when there is no draft is not an error.
func DiscardStudioDraft(ctx context.Context, db CommerceDB, workspaceID int) error {
	if workspaceID <= 0 {
		return errors.New("invalid store draft request")
	}
	if _, err := db.Exec(ctx, `DELETE FROM storefront_studio_hero_images WHERE workspace_id = $1`, workspaceID); err != nil {
		return err
	}
	return removeStudioDraft(ctx, db, workspaceID)
}

// removeStudioDraft deletes the draft and keeps its number on the store: the
// next draft goes on from there. Starting at 1 again would let a page opened
// on the old draft publish or replace the new one. The store is locked before
// the draft, as in PublishStudioDraft.
func removeStudioDraft(ctx context.Context, db CommerceDB, workspaceID int) error {
	_, err := db.Exec(ctx, `
		WITH s AS MATERIALIZED (SELECT workspace_id FROM storefronts WHERE workspace_id = $1 FOR UPDATE),
		gone AS (DELETE FROM storefront_studio_drafts d USING s WHERE d.workspace_id = s.workspace_id RETURNING d.revision)
		UPDATE storefronts SET last_studio_revision = gone.revision FROM gone WHERE storefronts.workspace_id = $1`, workspaceID)
	return err
}

// marshalTheme validates theme and returns the JSON to store. What is
// stored is re-read through the same strict decoder, so nothing reaches a
// table that would not load again.
func marshalTheme(theme domain.StoreTheme) (string, error) {
	if err := theme.Validate(); err != nil {
		return "", err
	}
	b, err := json.Marshal(theme)
	if err != nil {
		return "", err
	}
	if _, err := domain.DecodeStoreTheme(b); err != nil {
		return "", err
	}
	return string(b), nil
}
