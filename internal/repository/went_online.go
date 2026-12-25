package repository

import (
	"context"
	"log"
)

// A business is online when its store is switched on and shows at least
// one product: the rule the public store uses (#1164).
const onlineNowSQL = `EXISTS (SELECT 1 FROM storefronts s JOIN products p ON p.workspace_id = s.workspace_id
	WHERE s.workspace_id = $1 AND s.enabled AND p.online_published AND p.status = 'active'
	  AND p.online_price IS NOT NULL AND p.min_age IS NULL)`

// trackWentOnline runs write, a change that can put a product in front of
// customers, and records the first time the business went online (#1671).
// Every such change goes through it, on the same db or transaction as the
// change itself.
//
// Only the change that takes a business from offline to online records it.
// One that was online before this was recorded keeps no time, because
// "now" would be a false one; an online order is proof of that too.
// Recording never fails the change.
func trackWentOnline(ctx context.Context, db CommerceDB, workspaceID int, write func() error) error {
	var was bool
	readErr := db.QueryRow(ctx, `SELECT `+onlineNowSQL, workspaceID).Scan(&was)
	if readErr != nil {
		log.Printf("went online: read workspace=%d: %v", workspaceID, readErr)
	}
	if err := write(); err != nil {
		return err
	}
	if readErr != nil || was {
		return nil
	}
	if _, err := db.Exec(ctx, `
		INSERT INTO growth_conversion_events (workspace_id, event_type)
		SELECT $1, 'went_online' WHERE `+onlineNowSQL+`
		  AND NOT EXISTS (SELECT 1 FROM orders o WHERE o.workspace_id = $1 AND o.channel <> 'counter')
		ON CONFLICT (workspace_id, event_type) DO NOTHING`, workspaceID); err != nil {
		log.Printf("went online: record workspace=%d: %v", workspaceID, err)
	}
	return nil
}

// TimeWentOnline adds the seconds since the owner last used a sign-in link
// to a went_online event recorded in the last minute, for the Go online
// funnel (#1204). Without a used link the time stays unknown.
func TimeWentOnline(ctx context.Context, db CommerceDB, workspaceID, userID int) error {
	_, err := db.Exec(ctx, `
		UPDATE growth_conversion_events SET seconds_from_signin = (
			SELECT CASE WHEN max(t.used_at) IS NOT NULL
				THEN GREATEST(0, EXTRACT(EPOCH FROM now() - max(t.used_at)))::int END
			FROM login_tokens t WHERE t.user_id = $2 AND t.used_at IS NOT NULL)
		WHERE workspace_id = $1 AND event_type = 'went_online' AND seconds_from_signin IS NULL
		  AND occurred_at > now() - interval '1 minute'`, workspaceID, userID)
	return err
}
