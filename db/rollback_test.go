package db

import (
	"context"
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Down files are applied by hand during an incident (docs/migrations.md),
// so nothing else would notice a broken one. On an empty database, each
// must undo its migration well enough for it to apply again, and undoing
// them all, newest first, must leave no tables behind.
func TestDownMigrations(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()

	// A private schema: other test packages share this database.
	const schema = "rollback_drill"
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	ups, err := fs.Glob(migrationFiles, "migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(ups)
	run := func(name string) {
		t.Helper()
		sql, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	down := func(up string) string { return strings.TrimSuffix(up, ".up.sql") + ".down.sql" }
	tables := func() (names []string) {
		t.Helper()
		err := pool.QueryRow(ctx, `SELECT COALESCE(array_agg(tablename::text ORDER BY tablename), '{}')
			FROM pg_tables WHERE schemaname = $1`, schema).Scan(&names)
		if err != nil {
			t.Fatal(err)
		}
		return names
	}

	for _, up := range ups {
		run(up)
		run(down(up))
		run(up)
	}
	for i := len(ups) - 1; i >= 0; i-- {
		run(down(ups[i]))
	}
	if left := tables(); len(left) != 0 {
		t.Errorf("tables left after undoing everything: %v", left)
	}
	for _, up := range ups {
		run(up)
	}
}
