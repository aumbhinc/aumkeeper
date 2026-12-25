package repository

import (
	"context"
	"fmt"
	"strings"

	"aumkeeper/internal/domain"
	"github.com/jackc/pgx/v5"
)

// Changing many products at once (#1699): one statement per change, in one
// transaction with the history lines, however many products there are.

// BulkProduct is what such a change needs to know about one product.
type BulkProduct struct {
	ID                    int
	Name, Brand, Category string
	Online                bool // online_published
}

// BulkChange is what to do: put IDs[i] in Categories[i], or, with Offline,
// take IDs offline. Nothing here can put a product online.
type BulkChange struct {
	IDs        []int
	Categories []string
	Offline    bool
}

const bulkColumns = `p.id, p.name, p.brand, p.category, p.online_published`

type rowQueryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func bulkQuery(ctx context.Context, db rowQueryer, sql string, args ...any) ([]BulkProduct, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list products to change: %w", err)
	}
	defer rows.Close()
	var out []BulkProduct
	for rows.Next() {
		var p BulkProduct
		if err := rows.Scan(&p.ID, &p.Name, &p.Brand, &p.Category, &p.Online); err != nil {
			return nil, fmt.Errorf("scan product to change: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list products to change: %w", err)
	}
	return out, nil
}

// bulkSelect reads the products q asks for by the same conditions as the list.
func bulkSelect(workspaceID int, q ProductQuery) (string, []any) {
	where, args, _ := productWhere(workspaceID, q)
	return `SELECT ` + bulkColumns + `
		FROM products p
		JOIN workspaces w ON w.id = p.workspace_id
		LEFT JOIN product_images i ON i.product_id = p.id
		LEFT JOIN product_families f ON f.workspace_id = p.workspace_id AND f.id = p.family_id
		WHERE ` + strings.Join(where, " AND "), args
}

func (r *productRepository) BulkList(ctx context.Context, workspaceID int, q ProductQuery) ([]BulkProduct, error) {
	sql, args := bulkSelect(workspaceID, q)
	return bulkQuery(ctx, r.repos.DB, sql+` ORDER BY lower(p.name), p.id`, args...)
}

func (r *productRepository) BulkApply(ctx context.Context, workspaceID int, q ProductQuery, by domain.User, decide func([]BulkProduct) (BulkChange, error)) (int, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// The workspace before the products, as a sale does. Not shared with
	// another of these changes: each is judged against the catalog the one
	// before it left. Sales, which share the workspace, go on.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR NO KEY UPDATE`, workspaceID); err != nil {
		return 0, fmt.Errorf("lock workspace: %w", err)
	}
	// Locked, so a second tap waits here and then sees the first one's work.
	sql, args := bulkSelect(workspaceID, q)
	now, err := bulkQuery(ctx, tx, sql+` ORDER BY p.id FOR NO KEY UPDATE OF p`, args...)
	if err != nil {
		return 0, err
	}
	change, err := decide(now)
	if err != nil || len(change.IDs) == 0 {
		return 0, err
	}
	var changed int64
	if !change.Offline {
		// Read again here, with every row held, so nothing moves between this
		// judgement and the change.
		catalog, err := releaseCatalog(ctx, tx, workspaceID, true)
		if err != nil {
			return 0, err
		}
		if released := releasedBy(catalog, change.targets()); released != nil {
			return 0, released
		}
	}
	if change.Offline {
		// What unticking "online" on the publishing page does: the online
		// price and the ways to order it are kept.
		tag, err := tx.Exec(ctx, `
			WITH changed AS (
				UPDATE products SET online_published = FALSE, updated_at = now()
				WHERE workspace_id = $1 AND id = ANY($2::bigint[]) AND online_published
				RETURNING id
			)
			INSERT INTO product_events (workspace_id, product_id, summary, user_id, user_email)
			SELECT $1, id, 'Taken offline', NULLIF($3::bigint, 0), $4 FROM changed`,
			workspaceID, change.IDs, by.ID, by.Email)
		if err != nil {
			return 0, fmt.Errorf("take products offline: %w", err)
		}
		changed = tag.RowsAffected()
	} else {
		// The history lines read as a single edit's do (productChanges).
		tag, err := tx.Exec(ctx, `
			WITH wanted AS (
				SELECT t.id, t.category, p.category AS was
				FROM unnest($2::bigint[], $3::text[]) AS t(id, category)
				JOIN products p ON p.workspace_id = $1 AND p.id = t.id
				WHERE p.category <> t.category
			), changed AS (
				UPDATE products p SET category = wanted.category, updated_at = now()
				FROM wanted WHERE p.workspace_id = $1 AND p.id = wanted.id
				RETURNING p.id, wanted.was, wanted.category
			)
			INSERT INTO product_events (workspace_id, product_id, summary, user_id, user_email)
			SELECT $1, id, CASE WHEN was = '' THEN 'Category set to “' || category || '”'
				ELSE 'Category “' || was || '” → “' || category || '”' END, NULLIF($4::bigint, 0), $5 FROM changed`,
			workspaceID, change.IDs, change.Categories, by.ID, by.Email)
		if err != nil {
			return 0, fmt.Errorf("categorize products: %w", err)
		}
		changed = tag.RowsAffected()
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return int(changed), nil
}

func (r *productRepository) CategoryNames(ctx context.Context, workspaceID int) (filed, unfiled []BulkProduct, err error) {
	sql := `SELECT ` + bulkColumns + ` FROM products p WHERE p.workspace_id = $1 AND btrim(p.category) `
	if filed, err = bulkQuery(ctx, r.repos.DB, sql+`<> '' ORDER BY lower(p.name), p.id`, workspaceID); err != nil {
		return nil, nil, err
	}
	unfiled, err = bulkQuery(ctx, r.repos.DB, sql+`= '' ORDER BY lower(p.name), p.id`, workspaceID)
	return filed, unfiled, err
}
