package accounting_test

// Books 03 (#575) against a real database: balanced, one-sided, in-range
// journals of the workspace's own active accounts; atomic with the
// business event; one commit per event under retries and races; posted
// journals immutable. Skipped without TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

func booksPool(t *testing.T, schema string) *pgxpool.Pool {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		if c, err := pgxpool.New(context.Background(), dbURL); err == nil {
			c.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
			c.Close()
		}
	})
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

// book is one shop with its starter chart of accounts.
type book struct {
	ws       int64
	owner    domain.User
	accounts map[string]int64 // code -> id
}

func newBook(t *testing.T, pool *pgxpool.Pool, name string) book {
	t.Helper()
	ctx := context.Background()
	accounts := repository.NewAccountRepository(repository.New(pool))
	u, err := accounts.UpsertUser(ctx, "owner@"+name+".example")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	if err := accounting.SeedCatalog(ctx, pool, int64(ws.ID)); err != nil {
		t.Fatal(err)
	}
	b := book{ws: int64(ws.ID), owner: u, accounts: map[string]int64{}}
	rows, err := pool.Query(ctx, `SELECT code, id FROM accounting_accounts WHERE workspace_id = $1`, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var code string
		var id int64
		if err := rows.Scan(&code, &id); err != nil {
			t.Fatal(err)
		}
		b.accounts[code] = id
	}
	return b
}

func (b book) id(code string) int64 { return b.accounts[code] }

// cashSale is a simple two-line journal: cash 1100 against inventory 1160.
func (b book) cashSale(key string, cents int64) accounting.Journal {
	return accounting.Journal{
		WorkspaceID: b.ws, Date: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC), SourceKey: key, Description: "Counter sale",
		PostedBy: int64(b.owner.ID),
		Lines: []accounting.Line{
			{AccountID: b.id("1100"), DebitCents: cents},
			{AccountID: b.id("1160"), CreditCents: cents},
		},
	}
}

func count(t *testing.T, pool *pgxpool.Pool, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Acceptance 1: one-cent imbalance, zero amounts, overflow and another
// shop's account IDs are rejected, and nothing is left behind.
func TestPostRejects(t *testing.T) {
	pool := booksPool(t, "books_rejects")
	ctx := context.Background()
	a, b := newBook(t, pool, "shop-a"), newBook(t, pool, "shop-b")

	cases := map[string]func(*accounting.Journal){
		"one-cent imbalance": func(j *accounting.Journal) { j.Lines[1].CreditCents-- },
		"zero amount":        func(j *accounting.Journal) { j.Lines = append(j.Lines, accounting.Line{AccountID: a.id("1110")}) },
		"negative amount": func(j *accounting.Journal) {
			j.Lines = append(j.Lines, accounting.Line{AccountID: a.id("1110"), DebitCents: -5}, accounting.Line{AccountID: a.id("1120"), CreditCents: -5})
		},
		"both sides on a line": func(j *accounting.Journal) { j.Lines[0].CreditCents = 1 },
		"overflow": func(j *accounting.Journal) {
			j.Lines = []accounting.Line{
				{AccountID: a.id("1100"), DebitCents: math.MaxInt64}, {AccountID: a.id("1100"), DebitCents: math.MaxInt64},
				{AccountID: a.id("1160"), CreditCents: math.MaxInt64}, {AccountID: a.id("1160"), CreditCents: math.MaxInt64},
			}
		},
		"no date":         func(j *accounting.Journal) { j.Date = time.Time{} },
		"typo year":       func(j *accounting.Journal) { j.Date = time.Date(206, 12, 15, 0, 0, 0, 0, time.UTC) },
		"blank key":       func(j *accounting.Journal) { j.SourceKey = " " },
		"padded key":      func(j *accounting.Journal) { j.SourceKey = " sale:1" },
		"another shop":    func(j *accounting.Journal) { j.Lines[1].AccountID = b.id("1160") },
		"no such account": func(j *accounting.Journal) { j.Lines[1].AccountID = 1 << 40 },
		"other workspace": func(j *accounting.Journal) { j.WorkspaceID = b.ws },
	}
	for name, mutate := range cases {
		j := a.cashSale("reject:"+name, 1234)
		mutate(&j)
		if _, err := accounting.Post(ctx, pool, j); err == nil {
			t.Errorf("%s: posted", name)
		}
	}
	// Another shop's account is refused as such.
	j := a.cashSale("cross-shop", 1234)
	j.Lines[0].AccountID = b.id("1100")
	if _, err := accounting.Post(ctx, pool, j); !errors.Is(err, accounting.ErrAccount) {
		t.Errorf("cross-shop account: %v", err)
	}
	// An archived account takes no new postings.
	if _, err := pool.Exec(ctx, `UPDATE accounting_accounts SET active = false WHERE id = $1`, a.id("1130")); err != nil {
		t.Fatal(err)
	}
	j = a.cashSale("archived", 500)
	j.Lines[0].AccountID = a.id("1130")
	if _, err := accounting.Post(ctx, pool, j); !errors.Is(err, accounting.ErrAccount) {
		t.Errorf("archived account: %v", err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_journals`); n != 0 {
		t.Errorf("%d journals left behind by refused posts", n)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_lines`); n != 0 {
		t.Errorf("%d lines left behind", n)
	}

	// The database refuses an unbalanced journal even if Go is bypassed.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO accounting_journals (workspace_id, entry_date, source_key) VALUES ($1, '2026-12-15', 'raw') RETURNING id`, a.ws).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO accounting_lines (workspace_id, journal_id, account_id, debit_cents) VALUES ($1, $2, $3, 1000)`, a.ws, id, a.id("1100")); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO accounting_lines (workspace_id, journal_id, account_id, credit_cents) VALUES ($1, $2, $3, 999)`, a.ws, id, a.id("1160")); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE accounting_journals SET posted = true WHERE id = $1`, id); err == nil {
		t.Error("database posted a one-cent imbalance")
	}
}

// Acceptance 2: a failure after the stock change and before the journal
// is complete rolls back everything; a failure after the journal rolls it
// back too; success commits both.
func TestPostAtomicWithBusinessEvent(t *testing.T) {
	pool := booksPool(t, "books_atomic")
	ctx := context.Background()
	a, b := newBook(t, pool, "shop-a"), newBook(t, pool, "shop-b")
	products := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	tea, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: int(a.ws), SKU: "GT", Name: "Green tea", Unit: "each",
		Price: 4.50, Cost: 1.20, StockQuantity: 10, Status: domain.ProductStatusActive}, a.owner)
	if err != nil {
		t.Fatal(err)
	}
	stock := func() int {
		return count(t, pool, `SELECT stock_quantity FROM products WHERE id = $1`, tea.ID)
	}
	sale := func(key string) accounting.Journal {
		return accounting.Journal{WorkspaceID: a.ws, Date: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC), SourceKey: key,
			Lines: []accounting.Line{
				{AccountID: a.id("1100"), DebitCents: 900},
				{AccountID: a.id("4100"), CreditCents: 900},
				{AccountID: a.id("5100"), DebitCents: 240},
				{AccountID: a.id("1160"), CreditCents: 240},
			}}
	}
	// 1. The journal's last line fails (another shop's account) after the
	// stock was taken and the journal header was written.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE products SET stock_quantity = stock_quantity - 2 WHERE id = $1`, tea.ID); err != nil {
		t.Fatal(err)
	}
	bad := sale("sale:fails-midway")
	bad.Lines[3].AccountID = b.id("1160")
	if _, err := accounting.Post(ctx, tx, bad); !errors.Is(err, accounting.ErrAccount) {
		t.Fatalf("midway failure: %v", err)
	}
	// Even a caller that commits anyway gets no half journal.
	var headers int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM accounting_journals WHERE source_key = 'sale:fails-midway'`).Scan(&headers); err != nil {
		t.Fatal(err)
	}
	if headers != 0 {
		t.Errorf("a failed post left %d journal headers in the transaction", headers)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if stock() != 10 || count(t, pool, `SELECT COUNT(*) FROM accounting_lines`) != 0 {
		t.Errorf("rollback incomplete: stock %d", stock())
	}

	// 2. The journal posts, then the business event fails: both roll back.
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE products SET stock_quantity = stock_quantity - 2 WHERE id = $1`, tea.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.Post(ctx, tx, sale("sale:fails-after")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil { // e.g. the receipt insert failed
		t.Fatal(err)
	}
	if stock() != 10 || count(t, pool, `SELECT COUNT(*) FROM accounting_journals`) != 0 {
		t.Errorf("journal outlived its rolled-back sale")
	}

	// 3. Success commits both, once.
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE products SET stock_quantity = stock_quantity - 2 WHERE id = $1`, tea.ID); err != nil {
		t.Fatal(err)
	}
	id, err := accounting.Post(ctx, tx, sale("sale:ok"))
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if stock() != 8 || count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE id = $1 AND posted`, id) != 1 ||
		count(t, pool, `SELECT COUNT(*) FROM accounting_lines WHERE journal_id = $1`, id) != 4 {
		t.Errorf("committed sale: stock %d", stock())
	}
}

// Acceptance 3: matching approvals racing commit once; an identical replay
// returns the original; an altered replay is refused; posted lines can't
// be edited.
func TestPostReplayAndImmutability(t *testing.T) {
	pool := booksPool(t, "books_replay")
	ctx := context.Background()
	a, b := newBook(t, pool, "shop-a"), newBook(t, pool, "shop-b")

	first, err := accounting.PostEntry(ctx, pool, a.cashSale("sale:7", 1234))
	if err != nil || first.Replayed {
		t.Fatalf("first: %+v, %v", first, err)
	}
	// The cashier retries after a dropped connection; lines in another
	// order and another approver are still the same event.
	retry := a.cashSale("sale:7", 1234)
	retry.Lines[0], retry.Lines[1] = retry.Lines[1], retry.Lines[0]
	retry.PostedBy = 0
	retry.Description = "Counter sale (retry)"
	again, err := accounting.PostEntry(ctx, pool, retry)
	if err != nil || !again.Replayed || again.JournalID != first.JournalID {
		t.Fatalf("replay: %+v, %v", again, err)
	}
	altered := []func(*accounting.Journal){
		func(j *accounting.Journal) { j.Lines[0].DebitCents, j.Lines[1].CreditCents = 1235, 1235 },
		func(j *accounting.Journal) { j.Date = j.Date.AddDate(0, 0, 1) },
		func(j *accounting.Journal) { j.Lines[1].AccountID = a.id("1110") },
	}
	for i, mutate := range altered {
		j := a.cashSale("sale:7", 1234)
		mutate(&j)
		if _, err := accounting.PostEntry(ctx, pool, j); !errors.Is(err, accounting.ErrReplayConflict) {
			t.Errorf("altered replay %d: %v", i, err)
		}
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM accounting_lines WHERE journal_id = $1`, first.JournalID); n != 2 {
		t.Errorf("replays changed the journal: %d lines", n)
	}
	// The same event key in another shop is that shop's own event.
	other, err := accounting.PostEntry(ctx, pool, b.cashSale("sale:7", 1234))
	if err != nil || other.Replayed || other.JournalID == first.JournalID {
		t.Errorf("shop B: %+v, %v", other, err)
	}

	// Two approvals at once, each in its own business transaction.
	const racers = 8
	var wg sync.WaitGroup
	results := make([]accounting.Posted, racers)
	errs := make([]error, racers)
	for i := range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tx, err := pool.Begin(ctx)
			if err != nil {
				errs[i] = err
				return
			}
			defer tx.Rollback(ctx)
			j := a.cashSale("sale:race", 5000)
			j.PostedBy = int64(a.owner.ID)
			results[i], errs[i] = accounting.PostEntry(ctx, tx, j)
			if errs[i] == nil {
				errs[i] = tx.Commit(ctx)
			}
		}()
	}
	wg.Wait()
	fresh := 0
	for i := range racers {
		if errs[i] != nil {
			t.Errorf("racer %d: %v", i, errs[i])
			continue
		}
		if results[i].JournalID != results[0].JournalID {
			t.Errorf("racer %d got journal %d, racer 0 got %d", i, results[i].JournalID, results[0].JournalID)
		}
		if !results[i].Replayed {
			fresh++
		}
	}
	if fresh != 1 || count(t, pool, `SELECT COUNT(*) FROM accounting_journals WHERE source_key = 'sale:race'`) != 1 {
		t.Errorf("%d racers posted", fresh)
	}

	// Posted journals and lines can't be edited or deleted.
	for _, q := range []string{
		`UPDATE accounting_lines SET debit_cents = debit_cents + 1 WHERE journal_id = $1 AND debit_cents > 0`,
		`UPDATE accounting_lines SET account_id = account_id WHERE journal_id = $1`,
		`DELETE FROM accounting_lines WHERE journal_id = $1`,
		`UPDATE accounting_journals SET description = 'edited' WHERE id = $1`,
		`UPDATE accounting_journals SET entry_date = entry_date + 1 WHERE id = $1`,
		`DELETE FROM accounting_journals WHERE id = $1`,
	} {
		if _, err := pool.Exec(ctx, q, first.JournalID); err == nil {
			t.Errorf("allowed on a posted journal: %s", q)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO accounting_lines (workspace_id, journal_id, account_id, debit_cents) VALUES ($1, $2, $3, 1)`,
		a.ws, first.JournalID, a.id("1100")); err == nil {
		t.Error("added a line to a posted journal")
	}
}

// Provenance: the approving user and the reversed journal are recorded,
// and a reversal can only point at a posted journal of the same shop.
func TestPostProvenance(t *testing.T) {
	pool := booksPool(t, "books_provenance")
	ctx := context.Background()
	a, b := newBook(t, pool, "shop-a"), newBook(t, pool, "shop-b")

	sale, err := accounting.Post(ctx, pool, a.cashSale("sale:1", 2000))
	if err != nil {
		t.Fatal(err)
	}
	bSale, err := accounting.Post(ctx, pool, b.cashSale("sale:1", 2000))
	if err != nil {
		t.Fatal(err)
	}
	refund := a.cashSale("refund:1", 500)
	refund.Lines[0], refund.Lines[1] = accounting.Line{AccountID: a.id("1160"), DebitCents: 500}, accounting.Line{AccountID: a.id("1100"), CreditCents: 500}

	for name, ref := range map[string]int64{"another shop's journal": bSale, "no such journal": 1 << 40} {
		j := refund
		j.Reverses = ref
		if _, err := accounting.Post(ctx, pool, j); !errors.Is(err, accounting.ErrReverses) {
			t.Errorf("%s: %v", name, err)
		}
	}
	refund.Reverses = sale
	id, err := accounting.Post(ctx, pool, refund)
	if err != nil {
		t.Fatal(err)
	}
	var by, reverses int64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(posted_by, 0), COALESCE(reverses_journal_id, 0) FROM accounting_journals WHERE id = $1`, id).Scan(&by, &reverses); err != nil {
		t.Fatal(err)
	}
	if by != int64(a.owner.ID) || reverses != sale {
		t.Errorf("provenance: posted_by %d, reverses %d", by, reverses)
	}
	// Deleting the business still works with reversal references inside it.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('aumkeeper.delete_workspace', $1, true)`, fmt.Sprint(a.ws)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM accounting_lines WHERE workspace_id = $1`, a.ws); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM accounting_journals WHERE workspace_id = $1`, a.ws); err != nil {
		t.Errorf("deleting a business with a reversal: %v", err)
	}
}
