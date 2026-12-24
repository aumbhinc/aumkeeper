// Package db applies the SQL migrations in db/migrations at startup.
package db

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.up.sql
var migrationFiles embed.FS

// migrateLockID is an arbitrary constant for pg_advisory_lock so only one
// machine runs migrations at a time.
const migrateLockID = 727001

// migrateLockTimeout is how long a migration statement waits for a lock
// (#1443). While ALTER TABLE waits, every later query on that table waits
// behind it, so this is also how long one attempt can stall selling. Five
// seconds is long enough for ordinary requests to finish, and well under
// DefaultStatementTimeout, so the queries queued behind the migration
// still succeed. It is not a limit on how long a migration runs.
const migrateLockTimeout = 5 * time.Second

// Migrate applies every *.up.sql file that has not been applied yet, in
// file-name order, each in its own transaction. Applied versions are
// recorded in schema_migrations.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return withMigrationConn(ctx, pool, func(conn *pgxpool.Conn) error {
		return applyPending(ctx, conn)
	})
}

// withMigrationConn runs fn on one connection that holds the migration
// advisory lock and has the migration timeouts, and puts both back.
func withMigrationConn(ctx context.Context, pool *pgxpool.Pool, fn func(*pgxpool.Conn) error) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire conn: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrateLockID); err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	defer conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", migrateLockID)

	// Migrations may legitimately take longer than the per-query limit
	// the app uses (DB_STATEMENT_TIMEOUT), for example building an index on
	// a big table. Lift it on this connection and restore it afterwards.
	if _, err := conn.Exec(ctx, "SET statement_timeout = 0"); err != nil {
		return fmt.Errorf("lift statement timeout: %w", err)
	}
	defer conn.Exec(context.Background(), "RESET statement_timeout")

	// Set only after the advisory lock is held: lock_timeout applies to
	// advisory locks too, and another machine must wait for this one. A
	// migration that can't get a table lock fails with SQLSTATE 55P03, is
	// rolled back, and startup retries it with backoff.
	if _, err := conn.Exec(ctx, fmt.Sprintf("SET lock_timeout = %d", migrateLockTimeout.Milliseconds())); err != nil {
		return fmt.Errorf("set lock timeout: %w", err)
	}
	defer conn.Exec(context.Background(), "RESET lock_timeout")

	return fn(conn)
}

// applyPending applies the embedded migrations that are not recorded yet.
func applyPending(ctx context.Context, conn *pgxpool.Conn) error {
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	names, err := fs.Glob(migrationFiles, "migrations/*.up.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)

	for _, name := range names {
		version := strings.TrimSuffix(strings.TrimPrefix(name, "migrations/"), ".up.sql")

		var applied bool
		if err := conn.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)", version,
		).Scan(&applied); err != nil {
			return fmt.Errorf("check %s: %w", version, err)
		}
		if applied {
			continue
		}

		sql, err := migrationFiles.ReadFile(name)
		if err != nil {
			return err
		}

		if err := applyMigration(ctx, conn, version, string(sql)); err != nil {
			return err
		}
		log.Printf("✅ Applied migration %s", version)
	}
	return nil
}

// applyMigration runs one migration and records it in a single
// transaction, so a failure leaves nothing behind.
func applyMigration(ctx context.Context, conn *pgxpool.Conn, version, sql string) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		tx.Rollback(ctx)
		return fmt.Errorf("apply %s: %w", version, err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version) VALUES ($1)", version); err != nil {
		tx.Rollback(ctx)
		return fmt.Errorf("record %s: %w", version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit %s: %w", version, err)
	}
	return nil
}
