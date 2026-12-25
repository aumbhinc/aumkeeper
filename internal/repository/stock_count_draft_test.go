package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"aumkeeper/internal/domain"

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
