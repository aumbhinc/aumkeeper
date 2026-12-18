package db

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const activationPreviewScript = "maintenance/activation_preview.sql"

// The activation preview (#145) only reads: no statement that writes, and
// its own read-only transaction that ends with ROLLBACK.
func TestActivationPreviewChangesNothing(t *testing.T) {
	banned := regexp.MustCompile(`(?i)\b(INSERT|UPDATE|DELETE|TRUNCATE|DROP|ALTER|CREATE|GRANT)\b`)
	for _, stmt := range scriptStatements(t, activationPreviewScript) {
		if m := banned.FindString(stmt); m != "" {
			t.Errorf("activation preview contains %s: %.60s", m, stmt)
		}
	}
	raw, err := os.ReadFile(activationPreviewScript)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "BEGIN TRANSACTION READ ONLY;") || !strings.Contains(string(raw), "ROLLBACK;") {
		t.Error("activation preview must run in a read-only transaction and end with ROLLBACK")
	}
}

// Each of its three queries runs on the migrated schema, in a transaction
// that can only read, and returns its one row of counts.
func TestActivationPreviewRunsOnMigratedSchema(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not configured")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET TRANSACTION READ ONLY"); err != nil {
		t.Fatal(err)
	}
	ran := 0
	for _, stmt := range scriptStatements(t, activationPreviewScript) {
		if !strings.HasPrefix(strings.ToUpper(stmt), "SELECT") {
			continue // BEGIN, SET LOCAL and ROLLBACK belong to the script's own transaction
		}
		rows, err := tx.Query(ctx, stmt)
		if err != nil {
			t.Fatalf("%.60s: %v", stmt, err)
		}
		n := 0
		for rows.Next() {
			n++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("%.60s: %v", stmt, err)
		}
		if n != 1 {
			t.Errorf("%d rows, want 1, from: %.60s", n, stmt)
		}
		ran++
	}
	if ran != 3 {
		t.Fatalf("ran %d SELECT statements, want 3", ran)
	}
}
