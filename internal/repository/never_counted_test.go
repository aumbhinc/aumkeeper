package repository

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/digest"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A product at 0 that nobody ever counted is not out of stock (#1650): the
// rule, each reader that lists what to restock, and a second business.
func TestNeverCountedProducts(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE products, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	ws := newWorkspace(t, ctx, pool, "uncounted-a@example.test").ID
	rival := newWorkspace(t, ctx, pool, "uncounted-b@example.test").ID
	repo := NewProductRepository(New(pool))
	by := domain.User{Email: "uncounted-a@example.test"}
	add := func(ws int, sku string, stock int) int {
		t.Helper()
		p, err := repo.Create(ctx, domain.Product{WorkspaceID: ws, SKU: sku, Name: sku, Unit: "each", Price: 5, Cost: 2,
			StockQuantity: stock, ReorderLevel: 4, Status: domain.ProductStatusActive}, by)
		if err != nil {
			t.Fatal(err)
		}
		if p.NotCounted != (stock == 0) {
			t.Errorf("%s: created as not counted = %v", sku, p.NotCounted)
		}
		return p.ID
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	count := func(ws, id, n int) int {
		t.Helper()
		c, err := CreateStockCount(ctx, pool, ws, map[int]int{id: n}, "", "", -1, by)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	blank := add(ws, "BLANK", 0)
	stocked := add(ws, "STOCKED", 9)
	soldOut := add(ws, "SOLDOUT", 3)
	if _, err := repo.AdjustStock(ctx, ws, soldOut, -3, nil, domain.StockDamaged, "", by); err != nil {
		t.Fatal(err)
	}
	countedZero := add(ws, "COUNTEDZERO", 0)
	if err := PostStockCount(ctx, pool, ws, count(ws, countedZero, 0), nil, by); err != nil {
		t.Fatal(err)
	}
	draft := add(ws, "DRAFT", 0) // counted, but the count was not posted
	count(ws, draft, 0)
	discarded := add(ws, "DISCARDED", 0)
	if err := DiscardStockCount(ctx, pool, ws, count(ws, discarded, 0)); err != nil {
		t.Fatal(err)
	}
	rivalBlank := add(rival, "BLANK", 0)

	notCounted := func(ws int) string {
		t.Helper()
		ps, err := repo.List(ctx, ws)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range ps {
			one, err := repo.Get(ctx, ws, p.ID)
			if err != nil || one.NotCounted != p.NotCounted {
				t.Errorf("%s: Get says not counted = %v, List says %v (%v)", p.SKU, one.NotCounted, p.NotCounted, err)
			}
			if p.NotCounted {
				out = append(out, p.SKU)
			}
		}
		return strings.Join(out, " ")
	}
	if got := notCounted(ws); got != "BLANK DISCARDED DRAFT" {
		t.Fatalf("not counted: %s", got)
	}

	// Every list of what to restock has the two real zeros and nothing else.
	const restock = "COUNTEDZERO SOLDOUT"
	search := func(show string) string {
		t.Helper()
		ps, total, err := repo.Search(ctx, ws, ProductQuery{Show: show, Limit: 50})
		if err != nil || total != len(ps) {
			t.Fatalf("search %s: %d of %d, %v", show, len(ps), total, err)
		}
		var out []string
		for _, p := range ps {
			out = append(out, p.SKU)
		}
		return strings.Join(out, " ")
	}
	if got := search(ShowRestock); got != restock {
		t.Errorf("restock tab: %s", got)
	}
	if got := search(ShowUncounted); got != "BLANK DISCARDED DRAFT" {
		t.Errorf("not counted tab: %s", got)
	}
	if n, err := repo.Totals(ctx, ws); err != nil || n.Restock != 2 || n.OutOfStock != 2 || n.Uncounted != 3 || n.Active != 6 {
		t.Errorf("totals: %+v %v", n, err)
	}
	if n, err := NotCountedProducts(ctx, pool, ws); err != nil || n != 3 {
		t.Errorf("products not counted: %d %v", n, err)
	}
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	d, err := NewDashboardRepository(New(pool)).Business(ctx, ws, today, today, today, today)
	if err != nil || d.Restock != 2 || d.Uncounted != 3 {
		t.Errorf("dashboard: %d to restock, %d not counted, %v", d.Restock, d.Uncounted, err)
	}
	mail := digest.Workspace{ID: ws}
	if err := NewDigestStore(New(pool)).fill(ctx, &mail, today.Format("2006-01-02"), today); err != nil || mail.Stock.Count != 2 || len(mail.Stock.Items) != 2 {
		t.Errorf("digest: %+v %v", mail.Stock, err)
	}
	report, err := NewReportRepository(New(pool)).Executive(ctx, ws, today, today, today, today, today.AddDate(0, 0, 1))
	if err != nil || len(report.LowStock) != 2 || report.NotCounted != 3 {
		t.Errorf("executive report: %+v, %d not counted, %v", report.LowStock, report.NotCounted, err)
	}
	suggested, err := ReorderSuggestions(ctx, pool, ws)
	if err != nil || len(suggested) != 2 || suggested[0].SKU+" "+suggested[1].SKU != restock {
		t.Errorf("reorder suggestions: %+v %v", suggested, err)
	}
	// The owner decision is about the two real zeros: counting a blank
	// product at 0 makes it a different one.
	decision := func() string {
		t.Helper()
		ds, err := identifyByRecords(ctx, pool, ws, today, []domain.OwnerDecision{{WorkspaceID: ws, Kind: "inventory", Summary: "x"}})
		if err != nil {
			t.Fatal(err)
		}
		return ds[0].ID
	}
	before := decision()
	another := add(ws, "ANOTHER", 0)
	if decision() != before {
		t.Error("a product nobody has counted changes the restock decision")
	}

	// Setting it to 0 on purpose is remembered, once, and moves nothing.
	key := strings.Repeat("k", 20)
	for i := 0; i < 2; i++ {
		m, err := repo.SetStockOnce(ctx, ws, another, 0, key, time.Time{}, domain.StockCounted, "empty shelf", by)
		if err != nil || m.Balance != 0 || m.Change != 0 {
			t.Fatalf("set to 0: %+v %v", m, err)
		}
	}
	zero := 0
	if _, err := repo.AdjustStock(ctx, ws, blank, 0, &zero, domain.StockCorrection, "", by); err != nil {
		t.Fatal(err)
	}
	if got := notCounted(ws); got != "DISCARDED DRAFT" {
		t.Errorf("not counted after setting two to 0: %s", got)
	}
	if decision() == before {
		t.Error("a product set to 0 is not in the restock decision")
	}
	var saved int
	var note, email string
	if err := pool.QueryRow(ctx, `SELECT count(*), min(c.note), min(c.posted_email) FROM stock_counts c JOIN stock_count_lines l ON l.count_id = c.id
		WHERE l.product_id = $1 AND c.workspace_id = $2 AND c.status = 'posted'`, another, ws).Scan(&saved, &note, &email); err != nil {
		t.Fatal(err)
	}
	if saved != 1 || note != "Set to 0 on the product page: empty shelf" || email != by.Email {
		t.Errorf("%d counts saved, note %q by %q", saved, note, email)
	}
	// A product already counted gets no count of its own for the same thing.
	if _, err := repo.AdjustStock(ctx, ws, soldOut, 0, &zero, domain.StockCounted, "", by); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM stock_count_lines WHERE product_id = $1`, soldOut).Scan(&saved); err != nil || saved != 0 {
		t.Errorf("a sold out product got %d count lines, %v", saved, err)
	}

	// The other business: its product is its own, and cannot be counted here.
	if _, err := repo.AdjustStock(ctx, ws, rivalBlank, 0, &zero, domain.StockCounted, "", by); err != ErrNotFound {
		t.Errorf("counting another business's product: %v", err)
	}
	if _, err := repo.SetStockOnce(ctx, ws, rivalBlank, 0, strings.Repeat("r", 20), time.Time{}, domain.StockCounted, "", by); err != ErrNotFound {
		t.Errorf("counting another business's product with a key: %v", err)
	}
	if n, err := NotCountedProducts(ctx, pool, rival); err != nil || n != 1 || notCounted(rival) != "BLANK" {
		t.Errorf("the other business has %d not counted, %v", n, err)
	}

	// The store: a blank product can't be ordered and isn't sold out.
	exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled) VALUES ($1, 'uncounted-shop', 'Shop', true)`, ws)
	exec(`UPDATE products SET online_published = true, online_price = 5, online_pickup = true WHERE workspace_id = $1`, ws)
	store := Storefront{WorkspaceID: ws, Slug: "uncounted-shop"}
	public, err := PublicCatalog(ctx, pool, store, 0)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := PreviewCatalog(ctx, pool, ws, 0)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(public) != fmt.Sprint(preview) || len(public) != 7 {
		t.Errorf("the preview differs from the store, or %d products are not 7", len(public))
	}
	for _, p := range public {
		if want := p.ID == draft || p.ID == discarded; p.NotCounted != want || p.InStock != (p.ID == stocked) {
			t.Errorf("%s in the store: in stock %v, not counted %v", p.Name, p.InStock, p.NotCounted)
		}
		if one, err := PublicProductByID(ctx, pool, store, p.ID); err != nil || one != p {
			t.Errorf("%s's own page: %+v %v", p.Name, one, err)
		}
	}
}

// The rule reads the business's posted counts once for a query, however
// little memory Postgres has to plan with and however many products are
// asked about, in WHERE and as a selected column alike (#1650).
func TestNeverCountedReadsCountsOnce(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	const empty = "TRUNCATE products, users, workspaces RESTART IDENTITY CASCADE"
	defer conn.Exec(ctx, empty)
	for _, sql := range []string{
		empty,
		`INSERT INTO workspaces (id, name) VALUES (9001, 'Large')`,
		`INSERT INTO products (workspace_id, sku, name, stock_quantity) SELECT 9001, 'P' || g, 'P' || g, 0 FROM generate_series(1, 3000) g`,
		// 1,500 products set to 0 one by one.
		`INSERT INTO stock_counts (id, workspace_id, status, created_email, posted_at)
			SELECT 900000 + id, 9001, 'posted', 'x', NOW() FROM products WHERE id % 2 = 0`,
		`INSERT INTO stock_count_lines (count_id, product_id, expected, counted, applied_change)
			SELECT 900000 + id, id, 0, 0, 0 FROM products WHERE id % 2 = 0`,
		// And all of them again in ten whole counts.
		`INSERT INTO stock_counts (id, workspace_id, status, created_email, posted_at) SELECT 990000 + g, 9001, 'posted', 'x', NOW() FROM generate_series(1, 10) g`,
		`INSERT INTO stock_count_lines (count_id, product_id, expected, counted, applied_change)
			SELECT 990000 + g, id, 0, 0, 0 FROM products, generate_series(1, 10) g WHERE id % 2 = 0`,
		`ANALYZE products, stock_counts, stock_count_lines, stock_movements`,
		`SET work_mem = '64kB'`,
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	node := regexp.MustCompile(`(\S.*) \(actual rows=\d+ loops=(\d+)\)`)
	for what, sql := range map[string]string{
		"a condition":       `SELECT count(*) FROM products p WHERE p.workspace_id = $1 AND ` + neverCounted("$1"),
		"a selected column": `SELECT count(*) FILTER (WHERE ` + neverCounted("$1") + `) FROM products p WHERE p.workspace_id = $1`,
	} {
		var n int
		if err := conn.QueryRow(ctx, sql, 9001).Scan(&n); err != nil || n != 1500 {
			t.Errorf("%s: %d not counted, want 1500 (%v)", what, n, err)
		}
		rows, err := conn.Query(ctx, `EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) `+sql, 9001)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range plan {
			// One index probe a product is what the movements cost.
			m := node.FindStringSubmatch(line)
			if m == nil || strings.Contains(line, "stock_movements") {
				continue
			}
			if loops, _ := strconv.Atoi(m[2]); loops > 100 {
				t.Errorf("%s: %s ran %d times\n%s", what, m[1], loops, strings.Join(plan, "\n"))
				break
			}
		}
	}
}
