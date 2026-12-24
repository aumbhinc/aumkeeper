package repository

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration (#1594): a bulk step leaves out an unmarked product that
// looks like tobacco or alcohol, says so, publishes the rest and never
// touches another business. Runs only when TEST_DATABASE_URL points at a
// disposable database. Synthetic data only.
func TestBulkPublishLeavesOutLookAlikesIntegration(t *testing.T) {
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
	products := NewProductRepository(New(pool))
	n := 0
	create := func(wsID int, name, category string, price float64) int {
		t.Helper()
		n++
		p, err := products.Create(ctx, domain.Product{WorkspaceID: wsID, SKU: fmt.Sprintf("BULK-%d-%d", run, n), Name: name, Category: category, Price: price, StockQuantity: 5, Status: domain.ProductStatusActive}, domain.User{})
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	online := func(id int) bool {
		t.Helper()
		var on bool
		if err := pool.QueryRow(ctx, `SELECT online_published FROM products WHERE id=$1`, id).Scan(&on); err != nil {
			t.Fatal(err)
		}
		return on
	}
	other := newWorkspace(t, ctx, pool, fmt.Sprintf("bulk-other-%d@example.com", run))
	otherGum, otherCigs := create(other.ID, "Spearmint gum", "", 2), create(other.ID, "Marlboro Red", "", 9)

	steps := map[string]func(ws int, ids []int) (int64, int, error){
		"sell all": func(ws int, _ []int) (int64, int, error) {
			r, err := PublishCatalog(ctx, pool, ws)
			return r.Added, r.LeftOut, err
		},
		"sell the chosen": func(ws int, ids []int) (int64, int, error) {
			r, err := PublishProducts(ctx, pool, ws, append(ids, otherGum, otherCigs))
			return r.Added, r.LeftOut, err
		},
		"go online": func(ws int, _ []int) (int64, int, error) {
			r, err := GoOnline(ctx, pool, ws)
			return r.ProductsShown, r.LeftOut, err
		},
	}
	for name, step := range steps {
		ws := newWorkspace(t, ctx, pool, fmt.Sprintf("bulk-%d-%d@example.com", len(name), run))
		cigs, gum := create(ws.ID, "Marlboro Red", "", 9), create(ws.ID, "Spearmint gum", "Candy", 2)
		lager, rootBeer := create(ws.ID, "House 12 pack", "Beer", 11), create(ws.ID, "Root beer", "Soda", 2)
		ids := []int{cigs, gum, lager, rootBeer}
		added, left, err := step(ws.ID, ids)
		if err != nil || added != 2 || left != 2 {
			t.Fatalf("%s: added %d, left out %d (%v), want 2 and 2", name, added, left, err)
		}
		if online(cigs) || online(lager) || !online(gum) || !online(rootBeer) {
			t.Fatalf("%s: only the gum and the root beer should be online", name)
		}
		if online(otherGum) || online(otherCigs) {
			t.Fatalf("%s: published another business's product", name)
		}
		total, first, err := LeftOutOfBulk(ctx, pool, ws.ID, false, 1)
		if err != nil || total != 2 || len(first) != 1 || first[0].ID != cigs || first[0].Look != domain.LooksTobacco {
			t.Fatalf("%s: left out = %d %+v (%v)", name, total, first, err)
		}

		// The owner marks one and puts the other online: nothing is left to
		// ask, and the next bulk step has nothing to say.
		age := 21
		if err := SetProductMinAge(ctx, pool, ws.ID, cigs, &age); err != nil {
			t.Fatal(err)
		}
		if look, err := AgeQuestion(ctx, pool, ws.ID, lager); err != nil || look != domain.LooksAlcohol {
			t.Fatalf("%s: question for the lager = %q (%v)", name, look, err)
		}
		if look, err := AgeQuestion(ctx, pool, other.ID, lager); err != nil || look != "" {
			t.Fatalf("%s: another business was asked about the lager: %q (%v)", name, look, err)
		}
		if err := SaveOnlinePublishing(ctx, pool, ws.ID, lager, OnlinePublishing{Published: true, PriceCents: 1100, Pickup: true}); err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			if look, err := AgeQuestion(ctx, pool, ws.ID, id); err != nil || look != "" {
				t.Fatalf("%s: product %d still asks: %q (%v)", name, id, look, err)
			}
		}
		if r, err := PublishCatalog(ctx, pool, ws.ID); err != nil || r != (BulkPublish{}) {
			t.Fatalf("%s: a second bulk step: %+v (%v)", name, r, err)
		}
	}
}
