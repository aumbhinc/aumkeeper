package repository

import (
	"context"
	"errors"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Operation Aum Identity WP-01 (#1164): age-restricted products.
//
// A product with a minimum age (tobacco, vapor, alcohol) is sold in the
// store only. The database refuses to put it online
// (products_age_restricted_offline), and online ordering refuses it again,
// until online verification and a founder-controlled switch exist (#1171).
// Nothing here claims legal compliance: it only keeps these products out
// of unverified online sales.

// Allowed minimum ages; the database enforces the same range.
const (
	MinAgeLowest  = 18
	MinAgeHighest = 21
)

// ErrAgeRestrictedOnline means an age-restricted product was published,
// or ordered, online. Nothing was changed.
var ErrAgeRestrictedOnline = errors.New("age-restricted products are sold in store only")

// ErrInvalidMinAge means a minimum age outside MinAgeLowest..MinAgeHighest.
var ErrInvalidMinAge = errors.New("invalid minimum age")

// ValidMinAge reports whether age may be stored as a product's minimum age.
func ValidMinAge(age int) bool { return age >= MinAgeLowest && age <= MinAgeHighest }

// SetProductMinAge sets or clears (nil) a product's minimum customer age.
// Restricting a product takes it off the online store in the same
// statement, so it is never online and restricted at once. Clearing the
// restriction does not publish it again. It requires prior owner
// authorization and is scoped to the workspace.
func SetProductMinAge(ctx context.Context, db CommerceDB, workspaceID, productID int, minAge *int) error {
	if workspaceID <= 0 || productID <= 0 {
		return ErrNotFound
	}
	var age any
	if minAge != nil {
		if !ValidMinAge(*minAge) {
			return ErrInvalidMinAge
		}
		age = int16(*minAge)
	}
	tag, err := db.Exec(ctx, `
		UPDATE products SET min_age = $3::smallint,
		online_published = online_published AND $3::smallint IS NULL,
		updated_at = now()
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, productID, age)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

// ProductMinAge returns a product's minimum age, or nil if unrestricted.
func ProductMinAge(ctx context.Context, db CommerceDB, workspaceID, productID int) (*int, error) {
	var age *int16
	if err := db.QueryRow(ctx, `SELECT min_age FROM products WHERE workspace_id = $1 AND id = $2`,
		workspaceID, productID).Scan(&age); err != nil {
		return nil, err
	}
	if age == nil {
		return nil, nil
	}
	v := int(*age)
	return &v, nil
}

// refuseAgeRestricted returns ErrAgeRestrictedOnline if any of ids, in the
// workspace, is age-restricted. Online order creation calls it inside its
// transaction: a second check behind the database constraint.
func refuseAgeRestricted(ctx context.Context, tx pgx.Tx, workspaceID int, ids []int) error {
	var restricted bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM products
		WHERE workspace_id = $1 AND id = ANY($2) AND min_age IS NOT NULL)`,
		workspaceID, ids).Scan(&restricted); err != nil {
		return err
	}
	if restricted {
		return ErrAgeRestrictedOnline
	}
	return nil
}

// ageRestrictedViolation maps the database's refusal to publish a
// restricted product to ErrAgeRestrictedOnline.
func ageRestrictedViolation(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == "products_age_restricted_offline" {
		return ErrAgeRestrictedOnline
	}
	return err
}

// SetProductMinAgeLogged is SetProductMinAge for the product page (#1166):
// in the same statement it writes summary to the product's history, naming
// by. pgx.ErrNoRows when the product isn't in the workspace. The workspace
// is locked before the product, as a sale does (see shareWorkspace): the
// UPDATE can only match, and so lock, the product once ws has its row.
func SetProductMinAgeLogged(ctx context.Context, db CommerceDB, workspaceID, productID int, minAge *int, by domain.User, summary string) error {
	if workspaceID <= 0 || productID <= 0 {
		return ErrNotFound
	}
	var age any
	if minAge != nil {
		if !ValidMinAge(*minAge) {
			return ErrInvalidMinAge
		}
		age = int16(*minAge)
	}
	var id int
	err := db.QueryRow(ctx, `
		WITH ws AS MATERIALIZED (
			SELECT id FROM workspaces WHERE id = $1 FOR KEY SHARE
		), changed AS (
			UPDATE products SET min_age = $3::smallint,
			online_published = online_published AND $3::smallint IS NULL,
			updated_at = now()
			WHERE workspace_id = (SELECT id FROM ws) AND id = $2
			RETURNING id
		), logged AS (
			INSERT INTO product_events (workspace_id, product_id, summary, user_id, user_email)
			SELECT $1, id, $4, NULLIF($5::bigint, 0), $6 FROM changed
		)
		SELECT id FROM changed`,
		workspaceID, productID, age, summary, by.ID, by.Email).Scan(&id)
	return err
}

// RestrictedProductAges returns the minimum age of every age-restricted
// product in the workspace, by product id, for the products list badge.
func RestrictedProductAges(ctx context.Context, db CommerceDB, workspaceID int) (map[int]int, error) {
	rows, err := db.Query(ctx, `SELECT id, min_age FROM products WHERE workspace_id = $1 AND min_age IS NOT NULL`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]int{}
	for rows.Next() {
		var id int
		var age int16
		if err := rows.Scan(&id, &age); err != nil {
			return nil, err
		}
		out[id] = int(age)
	}
	return out, rows.Err()
}
