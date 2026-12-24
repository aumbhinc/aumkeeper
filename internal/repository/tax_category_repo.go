package repository

import (
	"context"
	"errors"
	"fmt"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrTaxCategory means a product was given a tax category its business
// doesn't have, or has retired. Nothing was saved.
var ErrTaxCategory = errors.New("no such tax category")

// ErrTaxCategoryInUse is returned when retiring a category that products
// still use: they would keep being taxed a way nobody can see or choose.
type ErrTaxCategoryInUse struct{ Products int }

func (e *ErrTaxCategoryInUse) Error() string {
	return fmt.Sprintf("%d products use this tax category", e.Products)
}

// TaxCategories lists workspaceID's categories (#1536), those in use first.
func (r *FinanceRepository) TaxCategories(ctx context.Context, workspaceID int) ([]domain.TaxCategory, error) {
	return taxCategories(ctx, r.repos.DB, workspaceID)
}

func taxCategories(ctx context.Context, q db, workspaceID int) ([]domain.TaxCategory, error) {
	rows, err := q.Query(ctx, `
		SELECT c.id, c.name, c.kind, c.rate::float8, c.active,
		       (SELECT count(*) FROM products p WHERE p.workspace_id = c.workspace_id AND p.tax_category_id = c.id AND p.status <> 'archived')::int
		FROM tax_categories c WHERE c.workspace_id = $1
		ORDER BY c.active DESC, c.rate DESC, lower(c.name), c.id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("tax categories: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.TaxCategory, error) {
		var c domain.TaxCategory
		err := row.Scan(&c.ID, &c.Name, &c.Kind, &c.Rate, &c.Active, &c.Products)
		return c, err
	})
}

// SaveTaxCategory adds a category (next.ID 0) or changes one, and records it
// in the settings' history. was is String of the category as the page showed
// it: if it has changed since, nothing is saved and ErrFinanceStale comes back, unless
// it is already next. ErrNotFound for someone who may not change financial
// settings, or a category of another business; ErrDuplicate for a name in
// use; *ErrTaxCategoryInUse when retiring one products use. Sales already
// made keep their own copy, so they never change.
func (r *FinanceRepository) SaveTaxCategory(ctx context.Context, workspaceID, userID int, was string, next domain.TaxCategory) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// The same lock every sale takes: a sale is priced wholly before or
	// wholly after the change.
	if err := tx.QueryRow(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR UPDATE`, workspaceID).Scan(new(int)); errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return fmt.Errorf("lock workspace: %w", err)
	}
	email, role, err := financeActor(ctx, tx, workspaceID, userID, false)
	if err != nil {
		return err
	}
	old := "" // nothing before
	if next.ID == 0 {
		_, err = tx.Exec(ctx, `INSERT INTO tax_categories (workspace_id, name, kind, rate) VALUES ($1, $2, $3, round($4::numeric, 3))`,
			workspaceID, next.Name, next.Kind, next.Rate)
		next.Active = true
	} else {
		now := domain.TaxCategory{ID: next.ID}
		err := tx.QueryRow(ctx, `
			SELECT name, kind, rate::float8, active,
			       (SELECT count(*) FROM products WHERE workspace_id = $1 AND tax_category_id = $2 AND status <> 'archived')::int
			FROM tax_categories WHERE workspace_id = $1 AND id = $2`, workspaceID, next.ID).Scan(&now.Name, &now.Kind, &now.Rate, &now.Active, &now.Products)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("tax category: %w", err)
		}
		if now.String() == next.String() {
			return nil
		}
		if now.String() != was {
			return ErrFinanceStale
		}
		if now.Active && !next.Active && now.Products > 0 {
			return &ErrTaxCategoryInUse{Products: now.Products}
		}
		old = now.String()
		_, err = tx.Exec(ctx, `UPDATE tax_categories SET name = $3, kind = $4, rate = round($5::numeric, 3), active = $6, updated_at = NOW()
			WHERE workspace_id = $1 AND id = $2`, workspaceID, next.ID, next.Name, next.Kind, next.Rate, next.Active)
		if err != nil {
			return taxCategoryError(err)
		}
	}
	if err != nil {
		return taxCategoryError(err)
	}
	if err := recordFinanceChange(ctx, tx, workspaceID, userID, email, role,
		domain.FinanceChange{Field: domain.FieldTaxCategory, Old: old, New: next.String()}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func taxCategoryError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrDuplicate
	}
	return fmt.Errorf("save tax category: %w", err)
}

// loadProductTax fills in how the products that have a category are taxed.
func loadProductTax(ctx context.Context, q db, workspaceID int, ids []int, products []domain.Product, index map[int]int) error {
	rows, err := q.Query(ctx, `
		SELECT p.id, c.name, c.kind, c.rate::float8
		FROM products p JOIN tax_categories c ON c.workspace_id = p.workspace_id AND c.id = p.tax_category_id
		WHERE p.workspace_id = $1 AND p.id = ANY($2) AND p.tax_category_id IS NOT NULL`, workspaceID, ids)
	if err != nil {
		return fmt.Errorf("product tax: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var t domain.LineTax
		if err := rows.Scan(&id, &t.Category, &t.Kind, &t.Rate); err != nil {
			return fmt.Errorf("scan product tax: %w", err)
		}
		products[index[id]].Tax = &t
	}
	return rows.Err()
}

// ProductTaxes is how the given products are taxed, for those that have a
// category; the rest follow the business's rate.
func ProductTaxes(ctx context.Context, q db, workspaceID int, ids []int) (map[int]*domain.LineTax, error) {
	products, index := make([]domain.Product, len(ids)), make(map[int]int, len(ids))
	for i, id := range ids {
		index[id] = i
	}
	if err := loadProductTax(ctx, q, workspaceID, ids, products, index); err != nil {
		return nil, err
	}
	out := map[int]*domain.LineTax{}
	for id, i := range index {
		if products[i].Tax != nil {
			out[id] = products[i].Tax
		}
	}
	return out, nil
}

// productTaxCategory checks a category being given to product p (ID 0 when
// it is new): it must be one of the business's own and still offered, or the
// one the product already has. Call it before the product is locked.
func productTaxCategory(ctx context.Context, tx pgx.Tx, p domain.Product) error {
	if p.TaxCategoryID == 0 {
		return nil
	}
	var kept bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products WHERE workspace_id = $1 AND id = $2 AND tax_category_id = $3)`,
		p.WorkspaceID, p.ID, p.TaxCategoryID).Scan(&kept); err != nil {
		return fmt.Errorf("product tax category: %w", err)
	}
	if kept {
		return nil
	}
	// Changes to categories lock the workspace, so none can be retired
	// between this and the commit.
	if err := tx.QueryRow(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR KEY SHARE`, p.WorkspaceID).Scan(new(int)); err != nil {
		return fmt.Errorf("product tax category: %w", err)
	}
	err := tx.QueryRow(ctx, `SELECT 1 FROM tax_categories WHERE workspace_id = $1 AND id = $2 AND active`,
		p.WorkspaceID, p.TaxCategoryID).Scan(new(int))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTaxCategory
	}
	if err != nil {
		return fmt.Errorf("product tax category: %w", err)
	}
	return nil
}
