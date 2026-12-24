package repository

import (
	"context"
	"fmt"
)

// GuestOrderPlaced reports whether the checkout with this token already
// placed an order in workspaceID. The caller must have verified the token's
// signature.
func GuestOrderPlaced(ctx context.Context, db StorefrontQueryer, workspaceID int, token string) (bool, error) {
	var placed bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM orders WHERE workspace_id = $1 AND client_token = $2)`,
		workspaceID, token).Scan(&placed); err != nil {
		return false, fmt.Errorf("guest order placed: %w", err)
	}
	return placed, nil
}
