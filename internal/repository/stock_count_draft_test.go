package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type draftFixture struct {
	pool *pgxpool.Pool
	repo ProductRepository
	ws   int
	by   domain.User
}

func newDraftFixture(t *testing.T) draftFixture {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "TRUNCATE products, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	ws := newWorkspace(t, ctx, pool, "draft@example.test")
	return draftFixture{pool: pool, repo: NewProductRepository(New(pool)), ws: ws.ID, by: domain.User{Email: "draft@example.test"}}
}

func (f draftFixture) product(t *testing.T, sku string) int {
	t.Helper()
	p, err := f.repo.Create(context.Background(), domain.Product{WorkspaceID: f.ws, SKU: sku, Name: sku, Unit: "each", Status: domain.ProductStatusActive}, f.by)
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

func (f draftFixture) setZero(t *testing.T, id int) {
	t.Helper()
	zero := 0
	if _, err := f.repo.AdjustStock(context.Background(), f.ws, id, 0, &zero, domain.StockCounted, "", f.by); err != nil {
		t.Fatal(err)
	}
}

func (f draftFixture) draft(t *testing.T, counted map[int]int) int {
	t.Helper()
	id, err := CreateStockCount(context.Background(), f.pool, f.ws, counted, "", "", -1, f.by)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Setting a product to 0 on its page agrees with an open draft that counted
// it at 0, so the draft can still be posted (#1650). A later count that says
// something else, or stock that moved after an agreeing one, still blocks it.
func TestDraftSurvivesAnAgreeingZero(t *testing.T) {
	f, ctx := newDraftFixture(t), context.Background()
	a, b := f.product(t, "A"), f.product(t, "B")
	id := f.draft(t, map[int]int{a: 0, b: 7})
	f.setZero(t, a)
	if err := PostStockCount(ctx, f.pool, f.ws, id, nil, f.by); err != nil {
		t.Fatalf("a draft that agrees with the later 0 is blocked: %v", err)
	}
	if p, err := f.repo.Get(ctx, f.ws, b); err != nil || p.StockQuantity != 7 {
		t.Errorf("B has %d, want 7 (%v)", p.StockQuantity, err)
	}

	var stale *ErrCountStale
	c := f.product(t, "C")
	id = f.draft(t, map[int]int{c: 5})
	f.setZero(t, c)
	if err := PostStockCount(ctx, f.pool, f.ws, id, nil, f.by); !errors.As(err, &stale) {
		t.Errorf("a draft of 5 after a later count of 0: %v, want stale", err)
	}

	d := f.product(t, "D")
	id = f.draft(t, map[int]int{d: 0})
	f.setZero(t, d)
	if _, err := f.repo.AdjustStock(ctx, f.ws, d, 3, nil, domain.StockReturned, "", f.by); err != nil {
		t.Fatal(err)
	}
	if err := PostStockCount(ctx, f.pool, f.ws, id, map[int]string{d: domain.CountExact}, f.by); !errors.As(err, &stale) {
		t.Errorf("a draft of 0 after a later count and a return: %v, want stale", err)
	}
}

// An open draft stays on the list of recent counts however many counts were
// posted after it (#1650); the rest follow newest first, as before.
func TestRecentCountsKeepOpenDrafts(t *testing.T) {
	f := newDraftFixture(t)
	draft := f.draft(t, map[int]int{f.product(t, "DRAFT"): 4})
	for i := range 20 {
		f.setZero(t, f.product(t, fmt.Sprintf("P%d", i)))
	}
	recent, err := RecentStockCounts(context.Background(), f.pool, f.ws, 20)
	if err != nil || len(recent) != 20 {
		t.Fatalf("%d counts, %v", len(recent), err)
	}
	if recent[0].ID != draft || recent[0].Status != domain.CountDraft {
		t.Errorf("the first is #%d (%s), want the open draft #%d", recent[0].ID, recent[0].Status, draft)
	}
	for i := 2; i < len(recent); i++ {
		if recent[i].ID >= recent[i-1].ID {
			t.Errorf("#%d is listed after #%d", recent[i].ID, recent[i-1].ID)
		}
	}
}

// Two counts can say the same number and leave different stock: one counted
// before a sale, posted keeping the sale, leaves 8 where it found 10. A
// draft that would put the 10 back is blocked (#1650).
func TestDraftBlockedWhenSameNumberLeftOtherStock(t *testing.T) {
	f, ctx := newDraftFixture(t), context.Background()
	id := f.product(t, "A")
	move := func(change int, reason string) {
		t.Helper()
		if _, err := f.repo.AdjustStock(ctx, f.ws, id, change, nil, reason, "", f.by); err != nil {
			t.Fatal(err)
		}
	}
	stock := func() int {
		t.Helper()
		p, err := f.repo.Get(ctx, f.ws, id)
		if err != nil {
			t.Fatal(err)
		}
		return p.StockQuantity
	}
	open := func() int64 {
		t.Helper()
		since, err := LatestStockMovement(ctx, f.pool, f.ws)
		if err != nil {
			t.Fatal(err)
		}
		return since
	}
	save := func(n int, since int64) int {
		t.Helper()
		c, err := CreateStockCount(ctx, f.pool, f.ws, map[int]int{id: n}, "", "", since, f.by)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	move(10, domain.StockReceived)
	form1 := open()
	move(-2, domain.StockDamaged) // two leave the shelf while form 1 is open
	colleague := save(10, open()) // counted before they left, saved after
	first := save(10, form1)
	if err := PostStockCount(ctx, f.pool, f.ws, first, map[int]string{id: domain.CountKeepChanges}, f.by); err != nil {
		t.Fatal(err)
	}
	if got := stock(); got != 8 {
		t.Fatalf("keeping the change leaves %d, want 8", got)
	}
	var stale *ErrCountStale
	if err := PostStockCount(ctx, f.pool, f.ws, colleague, nil, f.by); !errors.As(err, &stale) {
		t.Errorf("the colleague's draft: %v, want stale", err)
	}
	if got := stock(); got != 8 {
		t.Errorf("stock is %d, want 8", got)
	}

	// Two drafts that both match the stock can both be posted, and neither
	// changes anything.
	one, two := save(8, open()), save(8, open())
	before := open()
	for _, c := range []int{two, one} {
		if err := PostStockCount(ctx, f.pool, f.ws, c, nil, f.by); err != nil {
			t.Errorf("posting a count that matches: %v", err)
		}
	}
	if got := stock(); got != 8 || open() != before {
		t.Errorf("matching counts changed the stock to %d", got)
	}
}

// A sale can get its number before another product's and be saved after it.
// Whoever chose without seeing that sale is asked again, for a choice on the
// product and for one on all of them, so the sale is not overwritten (#1747).
func TestCountNeverOverwritesAnUnseenSale(t *testing.T) {
	for _, choose := range []func(a int) CountDecisions{
		func(a int) CountDecisions { return CountDecisions{Each: map[int]string{a: domain.CountExact}} },
		func(int) CountDecisions { return CountDecisions{All: domain.CountExact} },
	} {
		f, ctx := newDraftFixture(t), context.Background()
		a, b := f.product(t, "A"), f.product(t, "B")
		move := func(id, change int) {
			t.Helper()
			if _, err := f.repo.AdjustStock(ctx, f.ws, id, change, nil, domain.StockReceived, "", f.by); err != nil {
				t.Fatal(err)
			}
		}
		stock := func() int {
			t.Helper()
			p, err := f.repo.Get(ctx, f.ws, a)
			if err != nil {
				t.Fatal(err)
			}
			return p.StockQuantity
		}
		shown := func(id int) SeenMoves {
			t.Helper()
			c, err := GetStockCount(ctx, f.pool, f.ws, id)
			if err != nil {
				t.Fatal(err)
			}
			seen := SeenMoves{}
			for _, l := range c.Lines {
				if l.Changed() {
					seen[l.ProductID] = l.LastMove
				}
			}
			if len(seen) != 1 {
				t.Fatalf("the page asks about %d products, want 1", len(seen))
			}
			return ParseSeenMoves(seen.String())
		}
		move(a, 50)
		move(b, 50)
		id := f.draft(t, map[int]int{a: 49})
		move(a, -1)

		sale, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer sale.Rollback(ctx)
		if err := shareWorkspace(ctx, sale, f.ws); err != nil {
			t.Fatal(err)
		}
		if _, err := moveStock(ctx, sale, f.ws, a, -1, domain.StockSale, "", 0, f.by); err != nil {
			t.Fatal(err)
		}
		move(b, -1) // a higher number, saved first
		d := choose(a)
		d.Seen = shown(id)
		if err := sale.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := PostStockCountSeen(ctx, f.pool, f.ws, id, d, f.by); !errors.Is(err, ErrCountNeedsDecision) {
			t.Errorf("posted over a sale nobody saw: %v", err)
		}
		if n := stock(); n != 48 {
			t.Errorf("stock is %d, want 48", n)
		}
		d.Seen = shown(id)
		if err := PostStockCountSeen(ctx, f.pool, f.ws, id, d, f.by); err != nil {
			t.Errorf("after seeing it: %v", err)
		}
		if n := stock(); n != 49 {
			t.Errorf("stock is %d after seeing the sale, want 49", n)
		}
	}
}

// The same between opening the count form and saving the draft, and for a
// count made at an earlier time, where a long sale is saved late with an
// early time (#1747).
func TestCountBaselineIsPerProduct(t *testing.T) {
	f, ctx := newDraftFixture(t), context.Background()
	move := func(id, change int) {
		t.Helper()
		if _, err := f.repo.AdjustStock(ctx, f.ws, id, change, nil, domain.StockDamaged, "", f.by); err != nil {
			t.Fatal(err)
		}
	}
	// open starts a write-off of one that is saved by commit.
	open := func() (pgx.Tx, func(id int)) {
		t.Helper()
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := shareWorkspace(ctx, tx, f.ws); err != nil {
			t.Fatal(err)
		}
		return tx, func(id int) {
			t.Helper()
			if _, err := moveStock(ctx, tx, f.ws, id, -1, domain.StockDamaged, "", 0, f.by); err != nil {
				t.Fatal(err)
			}
		}
	}
	// asked posts the draft: first without a choice, which must be refused,
	// then keeping what moved.
	asked := func(d StockCountDraft, a, expected, current int) {
		t.Helper()
		d.Kind = domain.CountShelf
		id, err := SaveStockCount(ctx, f.pool, f.ws, d, f.by)
		if err != nil {
			t.Fatal(err)
		}
		c, err := GetStockCount(ctx, f.pool, f.ws, id)
		if err != nil {
			t.Fatal(err)
		}
		if l := c.Lines[0]; l.Expected != expected || l.Current != current || !l.Changed() {
			t.Errorf("expected %d, now %d, changed %v; want %d, %d and a change", l.Expected, l.Current, l.Changed(), expected, current)
		}
		if err := PostStockCountSeen(ctx, f.pool, f.ws, id, CountDecisions{Seen: SeenMoves{}}, f.by); !errors.Is(err, ErrCountNeedsDecision) {
			t.Errorf("posted without a choice: %v", err)
		}
		if err := PostStockCount(ctx, f.pool, f.ws, id, map[int]string{a: domain.CountKeepChanges}, f.by); err != nil {
			t.Error(err)
		}
		if p, err := f.repo.Get(ctx, f.ws, a); err != nil || p.StockQuantity != current {
			t.Errorf("stock is %d, want %d (%v)", p.StockQuantity, current, err)
		}
	}
	a, b := f.product(t, "A"), f.product(t, "B")
	for _, id := range []int{a, b} {
		if _, err := f.repo.AdjustStock(ctx, f.ws, id, 50, nil, domain.StockReceived, "", f.by); err != nil {
			t.Fatal(err)
		}
	}

	// Form open to draft: A's write-off has the lower number, and is saved
	// after the form was opened.
	tx, writeOff := open()
	defer tx.Rollback(ctx)
	writeOff(a)
	move(b, -1)
	since, err := LatestStockMovement(ctx, f.pool, f.ws)
	if err != nil {
		t.Fatal(err)
	}
	page, err := CountableProducts(ctx, f.pool, f.ws)
	if err != nil {
		t.Fatal(err)
	}
	seen := SeenMoves{}
	for _, p := range page {
		seen[p.ID] = p.LastMove
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	asked(StockCountDraft{Numbers: map[int]int{a: 50}, Since: since, Seen: seen}, a, 50, 49)

	// What moved so far is long before the counts below.
	old := func() {
		t.Helper()
		if _, err := f.pool.Exec(ctx, `UPDATE stock_movements SET created_at = created_at - interval '1 hour' WHERE workspace_id = $1`, f.ws); err != nil {
			t.Fatal(err)
		}
	}
	old()

	// Counted earlier: B's write-off began before the count and is saved
	// after A's, so the highest number has the earliest time.
	tx2, writeOff := open()
	defer tx2.Rollback(ctx)
	var at time.Time
	if err := f.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	move(a, -1)
	writeOff(b)
	if err := tx2.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	asked(StockCountDraft{Numbers: map[int]int{a: 49}, Since: -1, CountedAt: at}, a, 49, 48)

	old()
	// Counted earlier, and saved only after the file's products were read: a
	// write-off that began before the count has a time from before it, but
	// nobody has seen it.
	tx3, writeOff := open()
	defer tx3.Rollback(ctx)
	if err := f.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	products, err := CountProducts(ctx, f.pool, f.ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range products {
		seen[p.ID] = p.LastMove
	}
	writeOff(a)
	if err := tx3.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	asked(StockCountDraft{Numbers: map[int]int{a: 48}, Since: -1, CountedAt: at, Seen: seen}, a, 48, 47)
}

// A write-off that began before the time the owner gives and was saved after
// it, before the file was sent, can't be told from one that the count has in
// it. So the owner says which, and later sales still count (#1747).
func TestCountAsksWhatMovedAboutThen(t *testing.T) {
	for _, c := range []struct {
		counted                   int
		later                     int // sold after the count
		choice                    string
		stock, expected, variance int
	}{
		{50, 0, domain.CountKeepChanges, 49, 50, 0}, // counted before the write-off
		{49, 0, domain.CountAfterNear, 49, 49, 0},   // counted after it
		{49, -2, domain.CountAfterNear, 47, 49, 0},  // and two sold since
		{48, -2, domain.CountAfterNear, 46, 49, -1}, // and one was missing
		{50, -2, domain.CountKeepChanges, 47, 50, 0},
	} {
		f, ctx := newDraftFixture(t), context.Background()
		a := f.product(t, "A")
		if _, err := f.repo.AdjustStock(ctx, f.ws, a, 50, nil, domain.StockReceived, "", f.by); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(ctx, `UPDATE stock_movements SET created_at = created_at - interval '1 hour' WHERE workspace_id = $1`, f.ws); err != nil {
			t.Fatal(err)
		}
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := shareWorkspace(ctx, tx, f.ws); err != nil {
			t.Fatal(err)
		}
		var at time.Time
		if err := f.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		if _, err := moveStock(ctx, tx, f.ws, a, -1, domain.StockDamaged, "", 0, f.by); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if c.later != 0 {
			if _, err := f.repo.AdjustStock(ctx, f.ws, a, c.later, nil, domain.StockDamaged, "", f.by); err != nil {
				t.Fatal(err)
			}
		}
		products, err := CountProducts(ctx, f.pool, f.ws)
		if err != nil {
			t.Fatal(err)
		}
		seen := SeenMoves{a: products[0].LastMove}
		id, err := SaveStockCount(ctx, f.pool, f.ws, StockCountDraft{Kind: domain.CountShelf, Numbers: map[int]int{a: c.counted}, Since: -1, CountedAt: at, Seen: seen}, f.by)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range []CountDecisions{{Seen: seen}, {Seen: seen, All: domain.CountExact}} {
			if err := PostStockCountSeen(ctx, f.pool, f.ws, id, d, f.by); !errors.Is(err, ErrCountNeedsDecision) {
				t.Errorf("%+v: posted without saying which: %v", c, err)
			}
		}
		if err := PostStockCountSeen(ctx, f.pool, f.ws, id, CountDecisions{Seen: seen, Near: c.choice}, f.by); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
		p, err := f.repo.Get(ctx, f.ws, a)
		if err != nil {
			t.Fatal(err)
		}
		posted, err := GetStockCount(ctx, f.pool, f.ws, id)
		if err != nil {
			t.Fatal(err)
		}
		if l := posted.Lines[0]; p.StockQuantity != c.stock || l.Expected != c.expected || l.Variance() != c.variance {
			t.Errorf("%+v: stock %d, expected %d, difference %d", c, p.StockQuantity, l.Expected, l.Variance())
		}
	}
}

// A count between two write-offs that are both about its time: one is in it
// and one is not, so neither answer is right. The owner can leave the stock
// as it is, for one product or for all of them, and the product is then not
// said to be counted (#1747).
func TestCountCanLeaveAnUnsureProduct(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		f, ctx := newDraftFixture(t), context.Background()
		a, b := f.product(t, "A"), f.product(t, "B")
		move := func(id, change int) {
			t.Helper()
			if _, err := f.repo.AdjustStock(ctx, f.ws, id, change, nil, domain.StockDamaged, "", f.by); err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []int{a, b} {
			if _, err := f.repo.AdjustStock(ctx, f.ws, id, 50, nil, domain.StockReceived, "", f.by); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.pool.Exec(ctx, `UPDATE stock_movements SET created_at = created_at - interval '1 hour' WHERE workspace_id = $1`, f.ws); err != nil {
			t.Fatal(err)
		}
		move(a, -2)
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := shareWorkspace(ctx, tx, f.ws); err != nil {
			t.Fatal(err)
		}
		var at time.Time
		if err := f.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		if _, err := moveStock(ctx, tx, f.ws, a, -1, domain.StockDamaged, "", 0, f.by); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		products, err := CountProducts(ctx, f.pool, f.ws)
		if err != nil {
			t.Fatal(err)
		}
		seen := SeenMoves{}
		for _, p := range products {
			seen[p.ID] = p.LastMove
		}
		id, err := SaveStockCount(ctx, f.pool, f.ws, StockCountDraft{Kind: domain.CountShelf, Numbers: map[int]int{a: 48, b: 44}, Since: -1, CountedAt: at, Seen: seen}, f.by)
		if err != nil {
			t.Fatal(err)
		}
		d := CountDecisions{Seen: seen, Each: map[int]string{a: domain.CountLeave}}
		if bulk {
			d = CountDecisions{Seen: seen, Near: domain.CountLeave}
		}
		if err := PostStockCountSeen(ctx, f.pool, f.ws, id, d, f.by); err != nil {
			t.Fatal(err)
		}
		for product, want := range map[int]int{a: 47, b: 44} {
			if p, err := f.repo.Get(ctx, f.ws, product); err != nil || p.StockQuantity != want {
				t.Errorf("stock is %d, want %d (%v)", p.StockQuantity, want, err)
			}
		}
		c, err := GetStockCount(ctx, f.pool, f.ws, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(c.Lines) != 1 || c.Lines[0].ProductID != b || len(c.LeftOut.Rows) != 1 || c.LeftOut.Rows[0].Name != "A" {
			t.Errorf("counted %+v, left out %+v", c.Lines, c.LeftOut.Rows)
		}
	}
}
