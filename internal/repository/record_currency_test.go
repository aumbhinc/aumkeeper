package repository

import (
	"context"
	"errors"
	"os"
	"testing"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Every financial record keeps the currency it was made in, taken from its
// business by the database, and nothing turns an amount into another
// currency (#1338).
func TestRecordsKeepTheirCurrency(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}

	// All eight tables have both triggers, and no default that could stamp
	// dollars on a business in another currency.
	for _, table := range []string{"orders", "invoices", "invoice_payments", "ledger_entries",
		"accounting_journals", "purchase_orders", "purchase_order_bills", "payroll_runs"} {
		var triggers int
		var hasDefault bool
		if err := pool.QueryRow(ctx, `
			SELECT (SELECT count(*) FROM pg_trigger WHERE tgrelid = a.attrelid AND NOT tgisinternal
			          AND tgfoid IN ('stamp_record_currency'::regproc, 'keep_record_currency'::regproc)), a.atthasdef
			FROM pg_attribute a WHERE a.attrelid = $1::regclass AND a.attname = 'currency' AND a.attnotnull`, table).Scan(&triggers, &hasDefault); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if triggers != 2 || hasDefault {
			t.Errorf("%s: %d currency triggers, default %v; want 2 and none", table, triggers, hasDefault)
		}
	}

	accounts := NewAccountRepository(New(pool))
	create := func(email, country string) int {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		ws, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: email, Country: country})
		if err != nil {
			t.Fatal(err)
		}
		return ws.ID
	}
	us, np := create("us@example.com", "US"), create("np@example.com", "NP")

	const insert = `INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, amount) VALUES ($1, CURRENT_DATE, 'income', 'Sales', 250) RETURNING id, currency`
	for ws, want := range map[int]string{us: "USD", np: "NPR"} {
		var id int
		var code string
		if err := pool.QueryRow(ctx, insert, ws).Scan(&id, &code); err != nil || code != want {
			t.Fatalf("new record: %q, %v; want %s", code, err, want)
		}
	}
	refused := func(what, constraint, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.ConstraintName != constraint {
			t.Errorf("%s: %v, want it refused by %s", what, err, constraint)
		}
	}
	refused("dollars in a rupee business", "record_currency_matches_business",
		`INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, amount, currency) VALUES ($1, CURRENT_DATE, 'income', 'Sales', 1, 'USD')`, np)
	refused("relabelling a record", "record_currency_fixed", `UPDATE ledger_entries SET currency = 'USD' WHERE workspace_id = $1`, np)
	refused("changing the business's currency", "workspaces_currency_locked", `UPDATE workspaces SET currency = 'USD' WHERE id = $1`, np)
	refused("a business that doesn't exist", "ledger_entries_workspace_id_fkey",
		`INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, amount) VALUES (999999, CURRENT_DATE, 'income', 'Sales', 1)`)

	// After all of that, both amounts are what was typed.
	var changed int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ledger_entries WHERE amount <> 250`).Scan(&changed); err != nil || changed != 0 {
		t.Fatalf("%d amounts changed, %v", changed, err)
	}
}
