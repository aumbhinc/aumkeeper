package repository

import (
	"context"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
)

// A business is online when its store is switched on and shows at least
// one product: the rule the public store uses (#1164).
const onlineNowSQL = `EXISTS (SELECT 1 FROM storefronts s JOIN products p ON p.workspace_id = s.workspace_id
	WHERE s.workspace_id = $1 AND s.enabled AND p.online_published AND p.status = 'active'
	  AND p.online_price IS NOT NULL AND p.min_age IS NULL)`

// wentOnlineTrackedFrom is set safely after any likely deploy of this
// tracking, not at it: a business that was already online when the code
// arrived would otherwise be given a later "first" time. One created before
// it shows "not recorded" for going online unless it used the Go online
// steps, which record for every business. Unknown is acceptable; a wrong
// time shown as fact is not. A variable only so tests can set it (#1671).
var wentOnlineTrackedFrom = time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)

// trackWentOnline runs write, a change that can put a product in front of
// customers, and records the first time the business went online (#1671).
// Every such change goes through it, on the same db or transaction as the
// change itself.
//
// Only the change that takes a business from offline to online records it,
// only for businesses created since wentOnlineTrackedFrom, and never for one
// with an online order, which shows it was online before.
// Recording never fails the change (see aside).
func trackWentOnline(ctx context.Context, db CommerceDB, workspaceID int, write func() error) error {
	var was bool
	readErr := aside(ctx, db, func(ctx context.Context, db CommerceDB) error {
		return db.QueryRow(ctx, `SELECT `+onlineNowSQL, workspaceID).Scan(&was)
	})
	if readErr != nil {
		log.Printf("went online: read workspace=%d: %v", workspaceID, readErr)
	}
	if err := write(); err != nil {
		return err
	}
	if readErr != nil || was {
		return nil
	}
	if err := aside(ctx, db, func(ctx context.Context, db CommerceDB) error {
		_, err := db.Exec(ctx, `
			INSERT INTO growth_conversion_events (workspace_id, event_type)
			SELECT $1, 'went_online' WHERE `+onlineNowSQL+`
			  AND EXISTS (SELECT 1 FROM workspaces w WHERE w.id = $1 AND w.created_at >= $2)
			  AND NOT EXISTS (SELECT 1 FROM orders o WHERE o.workspace_id = $1 AND o.channel <> 'counter')
			ON CONFLICT (workspace_id, event_type) DO NOTHING`, workspaceID, wentOnlineTrackedFrom)
		return err
	}); err != nil {
		log.Printf("went online: record workspace=%d: %v", workspaceID, err)
	}
	return nil
}

// aside runs one tracking statement so that it cannot harm the change it
// rides on. A cancelled request doesn't reach it: cancelling a query
// closes its connection, and with it the caller's transaction. Inside a
// transaction it runs in a savepoint, so a failure undoes only itself, and
// gives up quickly rather than wait for a lock, so it can't take part in a
// deadlock.
func aside(ctx context.Context, db CommerceDB, run func(context.Context, CommerceDB) error) error {
	ctx = context.WithoutCancel(ctx)
	tx, ok := db.(pgx.Tx)
	if !ok {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return run(ctx, db)
	}
	return pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		var lock, statement string
		if err := sp.QueryRow(ctx, `SELECT current_setting('lock_timeout'), current_setting('statement_timeout')`).Scan(&lock, &statement); err != nil {
			return err
		}
		const set = `SELECT set_config('lock_timeout', $1, true), set_config('statement_timeout', $2, true)`
		if _, err := sp.Exec(ctx, set, "100ms", "2s"); err != nil {
			return err
		}
		if err := run(ctx, sp); err != nil {
			return err // rolling back the savepoint restores the settings
		}
		_, err := sp.Exec(ctx, set, lock, statement)
		return err
	})
}

// RecordWentOnline is the Go online steps' own record, for a business of any
// age, with the seconds since the owner last used a sign-in link (#1204).
// Publishing may have recorded the event moments before, without that time,
// so it is added to an event from the last minute.
func RecordWentOnline(ctx context.Context, db CommerceDB, workspaceID, userID int) error {
	if err := RecordOnboardingStep(ctx, db, workspaceID, userID, OnboardingWentOnline); err != nil {
		return err
	}
	_, err := db.Exec(ctx, `
		UPDATE growth_conversion_events SET seconds_from_signin = (
			SELECT CASE WHEN max(t.used_at) IS NOT NULL
				THEN GREATEST(0, EXTRACT(EPOCH FROM now() - max(t.used_at)))::int END
			FROM login_tokens t WHERE t.user_id = $2 AND t.used_at IS NOT NULL)
		WHERE workspace_id = $1 AND event_type = 'went_online' AND seconds_from_signin IS NULL
		  AND occurred_at > now() - interval '1 minute'`, workspaceID, userID)
	return err
}
