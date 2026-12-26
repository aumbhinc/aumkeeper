package repository

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// betweenDB runs a step after the products were read and before they are
// changed.
type betweenDB struct {
	*pgxpool.Pool
	step func()
}

func (d betweenDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.step()
	return d.Pool.Exec(ctx, sql, args...)
}

// Integration (#1499, #1594): switching many quote items to ordering leaves
// out one that looks like tobacco and has no age limit, and one renamed
// after it was read. Synthetic data only.
func TestTakeOrdersLeavesOutLookAlikesIntegration(t *testing.T) {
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
	run := time.Now().UnixNano() % 1_000_000_000
	ws := newWorkspace(t, ctx, pool, fmt.Sprintf("take-orders-%d@example.com", run))
	products := NewProductRepository(New(pool))
	quoteItem := func(name string) int {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: fmt.Sprintf("TAKE-%d-%s", run, name), Name: name, Price: 9, StockQuantity: 5, Status: domain.ProductStatusActive}, domain.User{})
		if err != nil {
			t.Fatal(err)
		}
		if err := SaveOnlinePublishing(ctx, pool, ws.ID, p.ID, OnlinePublishing{Published: true, PriceCents: 900, Inquiry: true}); err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	mode := func(id int) string {
		t.Helper()
		p, err := GetProductOnline(ctx, pool, ws.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		return p.Mode()
	}
	cigs, gum := quoteItem("Marlboro Red"), quoteItem("Spearmint gum")

	items, leftOut, err := PricedQuoteItems(ctx, pool, ws.ID)
	if err != nil || leftOut != 1 || len(items) != 1 || items[0].ID != gum {
		t.Fatalf("offered %+v, left out %d (%v), want the gum and 1", items, leftOut, err)
	}
	n, err := TakeOrdersFor(ctx, pool, ws.ID, []int{cigs, gum})
	if err != nil || n != 1 {
		t.Fatalf("changed %d (%v), want 1", n, err)
	}
	if mode(cigs) != SellQuote || mode(gum) != SellOrder {
		t.Fatalf("cigarettes are sold by %q and gum by %q, want quote and order", mode(cigs), mode(gum))
	}

	// Harmless when read, renamed before the change is written.
	mints, tea := quoteItem("Mints"), quoteItem("Green tea")
	racing := betweenDB{pool, func() {
		if _, err := pool.Exec(ctx, `UPDATE products SET name='Marlboro Gold' WHERE id=$1`, mints); err != nil {
			t.Error(err)
		}
	}}
	if n, err := TakeOrdersFor(ctx, racing, ws.ID, []int{mints, tea}); err != nil || n != 1 {
		t.Fatalf("with a rename in between: changed %d (%v), want 1", n, err)
	}
	if mode(mints) != SellQuote || mode(tea) != SellOrder {
		t.Fatalf("the renamed item is sold by %q and the tea by %q, want quote and order", mode(mints), mode(tea))
	}
}
