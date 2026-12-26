package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Recording that a business went online is a statistic: whatever goes wrong
// with it, the publish it rides on must happen (#1671).
func TestTrackingNeverCancelsAPublish(t *testing.T) {
	trackFrom(t, time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))
	f := newPOSFixture(t, "went-harmless")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := time.Now().UnixNano()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// business has one product and, if store, a live but empty store.
	business := func(tag string, store bool) (ws, product int) {
		t.Helper()
		w := newWorkspace(t, ctx, f.pool, fmt.Sprintf("harmless-%s-%d@example.test", tag, run))
		p := f.product(t, w, "TEA-"+tag, 5, 1)
		if store {
			exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled, pickup_address) VALUES ($1, $2, 'Shop', true, '1 Main St')`,
				w.ID, fmt.Sprintf("harmless-%s-%d", tag, run%1_000_000_000))
		}
		return w.ID, p.ID
	}
	online := func(tag string, ws int) {
		t.Helper()
		var shown int
		if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM storefronts s JOIN products p ON p.workspace_id = s.workspace_id
			WHERE s.workspace_id = $1 AND s.enabled AND p.online_published`, ws).Scan(&shown); err != nil || shown != 1 {
			t.Errorf("%s: publish did not happen: %d, %v", tag, shown, err)
		}
	}
	// oneTx publishes and opens the store in one transaction, the shape of
	// ActivateStore.
	oneTx := func(ws, product int) error {
		return pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR UPDATE`, ws); err != nil {
				return err
			}
			if _, err := PublishProducts(ctx, tx, ws, []int{product}); err != nil {
				return err
			}
			return PublishPickupStorefront(ctx, tx, ws)
		})
	}

	// The insert fails.
	pooled, pooledProduct := business("pool", true)
	single, _ := business("single", false)
	double, doubleProduct := business("double", true)
	name := fmt.Sprintf("break_went_online_%d", run)
	exec(`CREATE FUNCTION ` + name + `() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'broken statistic'; END $$`)
	exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON growth_conversion_events FOR EACH ROW
		WHEN (NEW.event_type = 'went_online' AND NEW.workspace_id IN (%d, %d, %d)) EXECUTE FUNCTION %s()`, name, pooled, single, double, name))
	defer func() { exec(`DROP FUNCTION ` + name + `() CASCADE`) }()

	if _, err := PublishProducts(ctx, f.pool, pooled, []int{pooledProduct}); err != nil {
		t.Errorf("pool: %v", err)
	}
	online("pool", pooled)
	if _, err := GoOnline(ctx, f.pool, single); err != nil {
		t.Errorf("single transaction: %v", err)
	}
	online("single transaction", single)
	if err := oneTx(double, doubleProduct); err != nil {
		t.Errorf("two publishes in one transaction: %v", err)
	}
	online("two publishes in one transaction", double)

	// The insert would have to wait for another transaction's lock.
	held, heldProduct := business("held", true)
	holder, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, `INSERT INTO growth_conversion_events (workspace_id, event_type) VALUES ($1, 'went_online')`, held); err != nil {
		t.Fatal(err)
	}
	wait, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	start := time.Now()
	err = pgx.BeginFunc(wait, f.pool, func(tx pgx.Tx) error {
		_, err := PublishProducts(wait, tx, held, []int{heldProduct})
		if err != nil {
			return err
		}
		// The publish's own settings are put back.
		var lock string
		if err := tx.QueryRow(wait, `SELECT current_setting('lock_timeout')`).Scan(&lock); err != nil || lock != "0" {
			t.Errorf("lock_timeout left as %q, %v", lock, err)
		}
		return nil
	})
	if err != nil || time.Since(start) > 5*time.Second {
		t.Errorf("publish waited on the statistic: %v after %v", err, time.Since(start))
	}
	online("locked insert", held)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// The read fails: the table it needs is locked.
	blind, blindProduct := business("blind", true)
	locker, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Rollback(context.Background())
	if _, err := locker.Exec(ctx, `LOCK TABLE storefronts IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	wait, stop = context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	err = pgx.BeginFunc(wait, f.pool, func(tx pgx.Tx) error {
		_, err := PublishProducts(wait, tx, blind, []int{blindProduct})
		return err
	})
	if err != nil {
		t.Errorf("publish with a failed read: %v", err)
	}
	if err := locker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	online("failed read", blind)

	// The request is cancelled once the product is written: the pool
	// caller's publish has happened, and is still recorded.
	gone, goneProduct := business("gone", true)
	request, hangUp := context.WithCancel(ctx)
	err = trackWentOnline(request, f.pool, gone, func() error {
		defer hangUp()
		_, err := f.pool.Exec(request, `UPDATE products SET online_published = true, online_price = 5, online_pickup = true WHERE id = $1`, goneProduct)
		return err
	})
	if err != nil {
		t.Errorf("cancelled request: %v", err)
	}
	var recorded int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM growth_conversion_events WHERE workspace_id = $1 AND event_type = 'went_online'`, gone).Scan(&recorded); err != nil || recorded != 1 {
		t.Errorf("cancelled request: recorded %d, %v", recorded, err)
	}
}
