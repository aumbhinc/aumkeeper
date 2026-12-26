package repository

import (
	"context"
	"os"
	"strconv"
)

// PickupRequests is an explicit per-workspace opt-in. A reused slug must
// never transfer permission to a different owner.
func (s Storefront) PickupRequests() bool {
	return s.WorkspaceID > 0 && os.Getenv("PICKUP_REQUEST_WORKSPACE_ID") == strconv.Itoa(s.WorkspaceID)
}

// CanRequestPickup only applies to products with no stock history.
// The cart and checkout call this only for insufficient stock.
func CanRequestPickup(ctx context.Context, db CommerceDB, s Storefront, id int) (bool, error) {
	if !s.PickupRequests() {
		return false, nil
	}
	var ok bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products p WHERE p.workspace_id=$1 AND p.id=$2 AND p.online_pickup AND p.online_published AND p.status='active' AND p.online_price IS NOT NULL AND `+neverCounted("$1")+`)`, s.WorkspaceID, id).Scan(&ok)
	return ok, err
}
