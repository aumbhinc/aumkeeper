package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Each business has one currency, fixed once it holds any amount (#1333).
func TestWorkspaceCurrency(t *testing.T) {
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
	accounts := NewAccountRepository(New(pool))
	create := func(email string, ws domain.Workspace) (domain.Workspace, domain.User) {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		ws.Name = email
		out, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", ws)
		if err != nil {
			t.Fatal(err)
		}
		return out, u
	}
	stored := func(id int) (country, code string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT country, currency FROM workspaces WHERE id = $1`, id).Scan(&country, &code); err != nil {
			t.Fatal(err)
		}
		return country, code
	}
	setCurrency := func(id int, code string) error {
		_, err := pool.Exec(ctx, `UPDATE workspaces SET currency = $2 WHERE id = $1`, id, code)
		return err
	}
	refused := func(err error, constraint string) bool {
		var pg *pgconn.PgError
		return errors.As(err, &pg) && pg.ConstraintName == constraint
	}

	// Nothing chosen: a US business in dollars, as before.
	us, _ := create("us@example.com", domain.Workspace{})
	if c, code := stored(us.ID); c != "US" || code != "USD" || us.Country != "US" || us.Currency != "USD" {
		t.Fatalf("default business: stored %s %s, returned %+v", c, code, us)
	}
	// The currency follows the country, and the session carries both.
	np, owner := create("np@example.com", domain.Workspace{Country: "NP"})
	if c, code := stored(np.ID); c != "NP" || code != "NPR" {
		t.Fatalf("Nepalese business: %s %s", c, code)
	}
	now := time.Now()
	hash := []byte("workspace-currency-session")
	if err := accounts.CreateSession(ctx, owner.ID, hash, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	acct, err := accounts.AccountBySession(ctx, hash, now)
	if err != nil {
		t.Fatal(err)
	}
	if acct.Workspace == nil || acct.Workspace.Country != "NP" || acct.Workspace.Currency != "NPR" {
		t.Fatalf("session business: %+v", acct.Workspace)
	}

	// An empty business can still correct a wrong choice.
	if err := setCurrency(np.ID, "USD"); err != nil {
		t.Fatalf("empty business: %v", err)
	}
	if err := setCurrency(np.ID, "NPR"); err != nil {
		t.Fatalf("empty business, back again: %v", err)
	}
	if err := setCurrency(np.ID, "rupees"); !refused(err, "workspaces_currency_code") {
		t.Fatalf("a currency that is not a code: %v", err)
	}

	// One amount fixes it, and only for the business that has it.
	if _, err := NewLedgerRepository(New(pool)).Create(ctx, domain.LedgerEntry{
		WorkspaceID: np.ID, Date: now, Kind: "expense", Category: "Rent", Amount: 500}, 0); err != nil {
		t.Fatal(err)
	}
	if err := setCurrency(np.ID, "USD"); !refused(err, "workspaces_currency_locked") {
		t.Fatalf("changing the currency of a business with an expense: %v", err)
	}
	if _, code := stored(np.ID); code != "NPR" {
		t.Fatalf("currency after the refused change: %s", code)
	}
	if err := setCurrency(us.ID, "NPR"); err != nil {
		t.Fatalf("another business's records blocked this one: %v", err)
	}
	// Everything else about the business still saves.
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET name = 'Renamed', currency = 'NPR' WHERE id = $1`, np.ID); err != nil {
		t.Fatalf("rename: %v", err)
	}
}

// Every table that can hold a business's amounts must fix its currency. A new
// one fails here until it is added to workspace_has_amounts, or listed below
// with the reason it does not count.
func TestCurrencyLockCoversMoneyTables(t *testing.T) {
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
	exempt := map[string]string{
		"accounting_bill_allocations": "needs a purchase_order_bills row",
		"accounting_lines":            "needs an accounting_journals row",
		"advice_decisions":            "needs a recommendation, which comes from a products, orders, invoices or purchase_orders row",
		"bank_deposit_matches":        "needs a bank_deposits row",
		"order_item_ingredients":      "needs an orders row",
		"pickup_events":               "needs an orders row",
		"imported_order_lines":        "needs an imported_orders row",
		"pos_import_facts":            "needs a pos_imports row",
		"product_packs":               "needs a products row",
		"purchase_order_lines":        "needs a purchase_orders row",
		"ai_spend_events":             "AumKeeper's own US dollar billing or AI cost, not the business's money",
		"ai_spend_limits":             "AumKeeper's own US dollar billing or AI cost, not the business's money",
		"plan_orders":                 "AumKeeper's own US dollar billing or AI cost, not the business's money",
		"plan_payments":               "AumKeeper's own US dollar billing or AI cost, not the business's money",
		"subscriptions":               "AumKeeper's own US dollar billing or AI cost, not the business's money",
	}
	rows, err := pool.Query(ctx, `
		SELECT DISTINCT c.table_name::text
		FROM information_schema.columns c
		JOIN information_schema.columns w ON w.table_schema = c.table_schema
			AND w.table_name = c.table_name AND w.column_name = 'workspace_id'
		JOIN information_schema.tables t ON t.table_schema = c.table_schema
			AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE'
		WHERE c.table_schema = current_schema()
		  AND (c.column_name ~ '(cents|price|cost|amount|wage)$' OR c.column_name = 'total')
		  AND c.data_type IN ('numeric', 'bigint', 'integer')
		  AND position('FROM ' || c.table_name || ' ' IN pg_get_functiondef('workspace_has_amounts(bigint)'::regprocedure)) = 0
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		if exempt[table] == "" {
			t.Errorf("table %s holds amounts but does not fix the business's currency", table)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
