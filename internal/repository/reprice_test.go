package repository

import (
	"context"
	"errors"
	"os"
	"regexp"
	"testing"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The page's list of what fixes a currency names every table the database's
// lock looks at, except those an owner enters again. Otherwise the owner
// would be sent to enter prices and refused at the end.
func TestCurrencyBlockersCoverTheLock(t *testing.T) {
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
	var def string
	if err := pool.QueryRow(ctx, `SELECT pg_get_functiondef('workspace_has_amounts(bigint)'::regprocedure)`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	from := regexp.MustCompile(`FROM ([a-z_]+)`)
	named := map[string]bool{"products": true, "product_packs": true, "price_tiers": true, "staff": true, "prospect_menu_items": true}
	for _, m := range from.FindAllStringSubmatch(currencyBlockers, -1) {
		named[m[1]] = true
	}
	for _, m := range from.FindAllStringSubmatch(def, -1) {
		if !named[m[1]] {
			t.Errorf("%s fixes the currency but is neither entered again nor named to the owner", m[1])
		}
	}
}

// Reprice writes only what was approved, for every kind of amount, and is
// refused whole when anything else is recorded.
func TestReprice(t *testing.T) {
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
	repos := New(pool)
	accounts, store := NewAccountRepository(repos), NewWorkspaceDataStore(repos)
	u, err := accounts.UpsertUser(ctx, "owner@example.com")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: "Shop"})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO products (workspace_id, sku, name, price, cost, online_price, wholesale_price) VALUES ($1, 'A', 'Shawl', 25, 10, 24, 18)`, ws.ID)
	exec(`INSERT INTO product_packs (workspace_id, product_id, name, units, price, wholesale_price) VALUES ($1, 1, 'Pair', 2, 45, 40)`, ws.ID)
	exec(`INSERT INTO price_tiers (workspace_id, product_id, min_qty, price) VALUES ($1, 1, 5, 22), ($1, 1, 9, 20)`, ws.ID)
	exec(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, phone_number, wage) VALUES ($1, 'Maya', 'S', 'Sales', 'm@example.com', '1', 15)`, ws.ID)
	items, version, err := store.RepriceItems(ctx, ws.ID)
	if err != nil || len(items) != 9 {
		t.Fatalf("%d items, %v; want 9: %+v", len(items), err, items)
	}
	in := RepriceInput{Country: "NP", Version: version, Cents: map[string]int64{
		"price-1": 300000, "online-1": 290000, "wholesale-1": 200000, "cost-1": 120000,
		"pack-1": 550000, "tier-1": 270000, "wage-1": 25000}}
	if err := store.Reprice(ctx, ws.ID, u.ID+1, in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("someone else: %v", err)
	}
	old := in
	old.Version = "x"
	if err := store.Reprice(ctx, ws.ID, u.ID, old); !errors.Is(err, ErrPricesChanged) {
		t.Fatalf("old list: %v", err)
	}
	// One recorded expense is enough to refuse, and refuses everything.
	exec(`INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, amount) VALUES ($1, CURRENT_DATE, 'expense', 'Rent', 1)`, ws.ID)
	if err := store.Reprice(ctx, ws.ID, u.ID, in); !errors.Is(err, ErrCurrencyFixed) {
		t.Fatalf("with an expense: %v", err)
	}
	st, err := store.CurrencyState(ctx, ws.ID)
	if err != nil || !st.HasAmounts || len(st.Blockers) != 1 || st.Blockers[0].Label != "income and expense entries" {
		t.Fatalf("state: %+v, %v", st, err)
	}
	exec(`DELETE FROM ledger_entries`)
	if err := store.Reprice(ctx, ws.ID, u.ID, in); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := pool.QueryRow(ctx, `SELECT concat_ws(' ', w.currency, p.price, p.online_price, p.wholesale_price, p.cost, k.price, COALESCE(k.wholesale_price::text, 'none'),
			(SELECT string_agg(min_qty || '=' || price, ',') FROM price_tiers), (SELECT wage FROM staff))
		FROM workspaces w, products p, product_packs k`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "NPR 3000.00 2900.00 2000.00 1200.00 5500.00 none 5=2700.00 250.00"; got != want {
		t.Fatalf("after: %s\nwant:  %s", got, want)
	}
}
