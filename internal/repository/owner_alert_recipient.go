package repository

import (
	"sync/atomic"
)

// verifiedOwnerEmailSQL is a subquery for where an owner alert about a
// workspace goes (#1281, the rule #1221 set for quote alerts): the sign-in
// email of the workspace's first owner whose email has been verified (they
// signed in with it). Never the store's public contact address, which anyone
// can type and nobody has proved they read. It yields an empty string when
// no owner has a verified email; the caller then sends nothing. workspace is
// the SQL expression for the workspace id.
func verifiedOwnerEmailSQL(workspace string) string {
	return `COALESCE((SELECT u.email FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = ` + workspace + ` AND m.role = 'owner'
		  AND u.email_verified_at IS NOT NULL AND u.email <> ''
		ORDER BY u.id LIMIT 1), '')`
}

// pickupAlertsWithoutOwner counts new pickup order alerts not sent because
// the workspace had no verified owner email, since this process started.
var pickupAlertsWithoutOwner atomic.Int64

// PickupAlertsWithoutOwner reports that count.
func PickupAlertsWithoutOwner() int64 { return pickupAlertsWithoutOwner.Load() }

// quoteAlertsWithoutOwner counts new quote request alerts not queued because
// the workspace had no verified owner email, since this process started.
var quoteAlertsWithoutOwner atomic.Int64

// QuoteAlertsWithoutOwner reports that count.
func QuoteAlertsWithoutOwner() int64 { return quoteAlertsWithoutOwner.Load() }
