package db

import (
	"context"
	"io/fs"
	"os"
	"regexp"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const registerReports = "202612290915_pos_imports"

// Several migrations replace workspace_has_amounts, and the last one to run
// wins. Each has to keep every table the one before it had, or the currency of
// a business with only those amounts could change.
func TestCurrencyLockNeverLosesATable(t *testing.T) {
	names, err := fs.Glob(migrationFiles, "migrations/*.up.sql") // sorted
	if err != nil {
		t.Fatal(err)
	}
	body := regexp.MustCompile(`(?s)FUNCTION workspace_has_amounts\(ws BIGINT\).*?\$\$(.*?)\$\$`)
	table := regexp.MustCompile(`FROM (\w+) WHERE workspace_id = ws`)
	var before []string
	var from string
	seen := 0
	for _, name := range names {
		sql, err := fs.ReadFile(migrationFiles, name)
		if err != nil {
			t.Fatal(err)
		}
		m := body.FindSubmatch(sql)
		if m == nil {
			continue
		}
		seen++
		has := map[string]bool{}
		var tables []string
		for _, f := range table.FindAllSubmatch(m[1], -1) {
			has[string(f[1])] = true
			tables = append(tables, string(f[1]))
		}
		for _, want := range before {
			if !has[want] {
				t.Errorf("%s leaves out %s, which %s had", name, want, from)
			}
		}
		before, from = tables, name
	}
	if seen < 4 || len(before) < 28 {
		t.Fatalf("read %d versions, the last with %d tables: the pattern no longer finds them", seen, len(before))
	}
}

// Orders from another system and kept register reports each fix the currency
// by themselves, on a new database and on one that ran every other migration
// first. Rolling the reports back keeps the orders' part.
func TestImportedAmountsFixTheCurrency(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	order := `INSERT INTO imported_orders (workspace_id, kind, number, number_key, order_date, total_cents, original)
		VALUES ($1, 'historical', '#1', '1', '2026-12-01', 500, '{}')`
	report := `INSERT INTO pos_imports (workspace_id, register, kind, file_name, first_day, last_day, through_day, by_day, sales_hash, fingerprint,
			row_count, skipped_count, net_cents, tax_cents, includes_tax, unsure, before_discounts, tax_unclear, created_email)
		VALUES ($1, 'Main', 'days', 'a.csv', '2026-12-01', '2026-12-01', '2026-12-01', true, repeat('a', 64), repeat('b', 64),
			1, 0, 500, 0, false, false, false, false, '')`

	fresh := func(t *testing.T, pool *pgxpool.Pool) {
		if err := Migrate(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	// As in production: everything else has run when the reports arrive.
	pending := func(t *testing.T, pool *pgxpool.Pool) {
		if _, err := pool.Exec(ctx, `CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW());
			INSERT INTO schema_migrations (version) VALUES ('`+registerReports+`')`); err != nil {
			t.Fatal(err)
		}
		fresh(t, pool)
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = $1`, registerReports); err != nil {
			t.Fatal(err)
		}
		fresh(t, pool)
	}
	for _, path := range []struct {
		name, schema string
		migrate      func(*testing.T, *pgxpool.Pool)
	}{{"new database", "currency_lock_fresh", fresh}, {"reports last", "currency_lock_pending", pending}} {
		t.Run(path.name, func(t *testing.T) {
			pool := privateSchemaPool(t, ctx, url, path.schema)
			path.migrate(t, pool)
			business := func(insert string) (id int) {
				t.Helper()
				if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name) VALUES ('Shop') RETURNING id`).Scan(&id); err != nil {
					t.Fatal(err)
				}
				if insert != "" {
					if _, err := pool.Exec(ctx, insert, id); err != nil {
						t.Fatal(err)
					}
				}
				return id
			}
			change := func(id int, locked bool) {
				t.Helper()
				_, err := pool.Exec(ctx, `UPDATE workspaces SET currency = 'NPR' WHERE id = $1`, id)
				if !locked {
					if err != nil {
						t.Fatalf("a business without amounts: %v", err)
					}
					return
				}
				if pg, ok := err.(*pgconn.PgError); !ok || pg.ConstraintName != "workspaces_currency_locked" {
					t.Fatalf("the currency of a business with amounts changed: %v", err)
				}
			}
			withOrder := business(order)
			change(business(""), false)
			change(withOrder, true)
			change(business(report), true)

			down, err := os.ReadFile("migrations/" + registerReports + ".down.sql")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, string(down)); err != nil {
				t.Fatal(err)
			}
			change(withOrder, true)
			change(business(""), false)
		})
	}
}
