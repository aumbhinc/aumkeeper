package repository

import (
	"context"
	"errors"
	"fmt"

	"aumkeeper/internal/domain"
)

// Dishes, part 3 (#1555): a product's usual preparation time.
//
// It is only a suggestion. When an online pickup order is accepted, the
// ready time the page offers is the longest usual time among its lines
// (PickupWorkflow.PrepMinutes); the owner or staff member accepting it can
// change it. A product with no time changes nothing.

// Allowed preparation times, in minutes; the database enforces the same
// range (products_prep_minutes_range), and accepting an order allows the
// same.
const (
	PrepMinutesLowest  = 1
	PrepMinutesHighest = 1440
)

// ErrInvalidPrepMinutes means a preparation time outside
// PrepMinutesLowest..PrepMinutesHighest.
var ErrInvalidPrepMinutes = errors.New("invalid preparation time")

// ValidPrepMinutes reports whether n may be stored as a usual preparation time.
func ValidPrepMinutes(n int) bool { return n >= PrepMinutesLowest && n <= PrepMinutesHighest }

// ProductPrepMinutes returns a product's usual preparation time, or nil
// when it has none. pgx.ErrNoRows when the product isn't in the workspace.
func ProductPrepMinutes(ctx context.Context, db CommerceDB, workspaceID, productID int) (*int, error) {
	var m *int16
	if err := db.QueryRow(ctx, `SELECT prep_minutes FROM products WHERE workspace_id = $1 AND id = $2`,
		workspaceID, productID).Scan(&m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, nil
	}
	v := int(*m)
	return &v, nil
}

// SetProductPrepMinutes sets or clears (nil) a product's usual preparation
// time and, when it changed, writes the change to the product's history,
// naming by, in the same statement. Saving the time it already has changes
// nothing. pgx.ErrNoRows when the product isn't in the workspace. The
// workspace is locked before the product, as a sale does (shareWorkspace).
func SetProductPrepMinutes(ctx context.Context, db CommerceDB, workspaceID, productID int, minutes *int, by domain.User) error {
	if workspaceID <= 0 || productID <= 0 {
		return ErrNotFound
	}
	var m any
	summary := "Usual preparation time removed"
	if minutes != nil {
		if !ValidPrepMinutes(*minutes) {
			return ErrInvalidPrepMinutes
		}
		m = int16(*minutes)
		summary = "Usual preparation time set to " + PrepMinutesLabel(*minutes)
	}
	var id int
	return db.QueryRow(ctx, `
		WITH ws AS MATERIALIZED (
			SELECT id FROM workspaces WHERE id = $1 FOR KEY SHARE
		), target AS MATERIALIZED (
			SELECT id FROM products WHERE workspace_id = (SELECT id FROM ws) AND id = $2 FOR UPDATE
		), changed AS (
			UPDATE products SET prep_minutes = $3::smallint, updated_at = now()
			WHERE id = (SELECT id FROM target) AND prep_minutes IS DISTINCT FROM $3::smallint
			RETURNING id
		), logged AS (
			INSERT INTO product_events (workspace_id, product_id, summary, user_id, user_email)
			SELECT $1, id, $4, NULLIF($5::bigint, 0), $6 FROM changed
		)
		SELECT id FROM target`,
		workspaceID, productID, m, summary, by.ID, by.Email).Scan(&id)
}

// PrepMinutesLabel says a preparation time in words: "25 minutes",
// "1 hour 30 minutes", "2 hours".
func PrepMinutesLabel(minutes int) string {
	h, m := minutes/60, minutes%60
	unit := func(n int, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	switch {
	case h == 0:
		return unit(m, "minute")
	case m == 0:
		return unit(h, "hour")
	default:
		return unit(h, "hour") + " " + unit(m, "minute")
	}
}
