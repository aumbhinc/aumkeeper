package db

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const cleanSlateScript = "maintenance/clean_slate_inventory.sql"

// Without comments and psql meta-commands, the script's statements.
func cleanSlateStatements(t *testing.T) []string {
	t.Helper()
	return scriptStatements(t, cleanSlateScript)
}

// scriptStatements is a maintenance script's statements, without comments
// and psql meta-commands.
func scriptStatements(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "--") || strings.HasPrefix(trimmed, `\`) {
			continue
		}
		kept = append(kept, line)
	}
	var out []string
	for _, stmt := range strings.Split(strings.Join(kept, "\n"), ";") {
		if s := strings.TrimSpace(stmt); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func TestCleanSlateInventoryChangesNothing(t *testing.T) {
	banned := regexp.MustCompile(`(?i)\b(INSERT|UPDATE|DELETE|TRUNCATE|DROP|ALTER|CREATE|GRANT)\b`)
	for _, stmt := range cleanSlateStatements(t) {
		if m := banned.FindString(stmt); m != "" {
			t.Errorf("inventory script contains %s: %.60s", m, stmt)
		}
	}
	raw, err := os.ReadFile(cleanSlateScript)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "BEGIN TRANSACTION READ ONLY;") || !strings.Contains(string(raw), "ROLLBACK;") {
		t.Error("inventory script must run in a read-only transaction and end with ROLLBACK")
	}
}

func TestCleanSlateInventoryRunsOnMigratedSchema(t *testing.T) {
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
	if _, err := tx.Exec(ctx, "INSERT INTO workspaces (name) VALUES ('clean slate inventory')"); err != nil {
		t.Fatal(err)
	}
	// From here the transaction can only read, as it would in production.
	if _, err := tx.Exec(ctx, "SET TRANSACTION READ ONLY"); err != nil {
		t.Fatal(err)
	}
	ran := 0
	for _, stmt := range cleanSlateStatements(t) {
		upper := strings.ToUpper(stmt)
		if !strings.HasPrefix(upper, "SELECT") {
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
		if n == 0 {
			t.Errorf("no rows from: %.60s", stmt)
		}
		ran++
	}
	if ran != 2 {
		t.Fatalf("ran %d SELECT statements, want 2", ran)
	}
}
