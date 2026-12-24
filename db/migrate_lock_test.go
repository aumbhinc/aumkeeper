package db

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A migration blocked by an open transaction must give up within
// migrateLockTimeout, leave nothing half applied and succeed on the next
// try (#1443). The wait for the advisory lock must not be cut short.
func TestMigrationLockTimeout(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	// A private schema: other test packages share this database.
	const schema = "migrate_lock_drill"
	pool := func(maxConns int32) *pgxpool.Pool {
		cfg, err := pgxpool.ParseConfig(url)
		if err != nil {
			t.Fatal(err)
		}
		cfg.MaxConns = maxConns
		cfg.ConnConfig.RuntimeParams["search_path"] = schema
		cfg.ConnConfig.RuntimeParams["statement_timeout"] = DefaultStatementTimeout
		p, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	admin := pool(4)
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE; CREATE SCHEMA " + schema)
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	exec(`CREATE TABLE schema_migrations (version TEXT PRIMARY KEY);
		CREATE TABLE busy (id INT)`)

	// One connection, so the settings checked afterwards are those of the
	// connection the migration used.
	migrator := pool(1)
	const migration = `CREATE TABLE added_first (id INT); ALTER TABLE busy ADD COLUMN added TEXT`
	migrate := func() error {
		return withMigrationConn(ctx, migrator, func(conn *pgxpool.Conn) error {
			return applyMigration(ctx, conn, "lock_drill", migration)
		})
	}
	restored := func() {
		t.Helper()
		var lock, statement string
		if err := migrator.QueryRow(ctx,
			"SELECT current_setting('lock_timeout'), current_setting('statement_timeout')",
		).Scan(&lock, &statement); err != nil {
			t.Fatal(err)
		}
		if lock != "0" || statement != DefaultStatementTimeout {
			t.Fatalf("after migrating: lock_timeout=%s statement_timeout=%s", lock, statement)
		}
	}
	applied := func() (table, column, recorded bool) {
		t.Helper()
		if err := admin.QueryRow(ctx, `SELECT
			to_regclass('added_first') IS NOT NULL,
			EXISTS (SELECT 1 FROM information_schema.columns
				WHERE table_schema = current_schema() AND table_name = 'busy' AND column_name = 'added'),
			EXISTS (SELECT 1 FROM schema_migrations WHERE version = 'lock_drill')`,
		).Scan(&table, &column, &recorded); err != nil {
			t.Fatal(err)
		}
		return
	}

	// An open transaction that has only read the table is enough to block
	// ALTER TABLE.
	holder, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, "SELECT count(*) FROM busy"); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	result := make(chan error, 1)
	go func() { result <- migrate() }()

	// Once the migration is queued for the table, a later query waits
	// behind it, but only until the migration gives up.
	for waiting := false; !waiting; {
		if err := admin.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM pg_locks WHERE relation = to_regclass('busy') AND NOT granted)",
		).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			t.Fatalf("migration ended before queuing for the lock: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	queued := time.Now()
	exec("SELECT count(*) FROM busy")
	if took := time.Since(queued); took > migrateLockTimeout+3*time.Second {
		t.Errorf("a query behind the migration waited %v", took)
	}

	err = <-result
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("want lock_not_available (55P03), got %v", err)
	}
	if took := time.Since(start); took < migrateLockTimeout || took > migrateLockTimeout+5*time.Second {
		t.Errorf("gave up after %v, want about %v", took, migrateLockTimeout)
	}
	if table, column, recorded := applied(); table || column || recorded {
		t.Fatalf("half applied: table=%v column=%v recorded=%v", table, column, recorded)
	}
	restored()
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// Another machine holds the advisory lock for longer than the lock
	// timeout: this one waits for it, then applies the migration.
	other, err := admin.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	if _, err := other.Exec(ctx, "SELECT pg_advisory_lock($1)", migrateLockID); err != nil {
		t.Fatal(err)
	}
	defer other.Exec(context.Background(), "SELECT pg_advisory_unlock_all()")
	go func() { result <- migrate() }()
	select {
	case err := <-result:
		t.Fatalf("did not wait for the advisory lock: %v", err)
	case <-time.After(migrateLockTimeout + time.Second):
	}
	if _, err := other.Exec(ctx, "SELECT pg_advisory_unlock($1)", migrateLockID); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatalf("next try: %v", err)
	}
	if table, column, recorded := applied(); !table || !column || !recorded {
		t.Fatalf("not applied: table=%v column=%v recorded=%v", table, column, recorded)
	}
	restored()
}
