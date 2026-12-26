package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Code that came to main after #1158 was written reads stock in its own
// queries. A dish keeps no stock, so none of them may treat it as out of
// stock, uncounted, to reorder or to count (merge of #1161 onto main,
// 26 Dec 2026).
func TestMadeToOrderOnTodaysMain(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "main-dish@example.test")
	actor := domain.User{ID: ws.CreatedBy}
	products := NewProductRepository(New(pool))
	dish, err := products.Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "D1", Name: "Fried chicken", Unit: "each", Price: 9, Cost: 3,
		Status: domain.ProductStatusActive, MadeToOrder: true}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if dish.NotCounted {
		t.Error("a new dish is called not counted")
	}

	// A business that sells only dishes: none of it is to reorder, uncounted
	// or out of stock, and the first-sale tour asks for no stock.
	repo := products.(*productRepository)
	totals, err := repo.Totals(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if totals.Restock != 0 || totals.OutOfStock != 0 || totals.Uncounted != 0 || totals.NoReorderLevel != 0 {
		t.Errorf("totals with one dish: %+v", totals)
	}
	for _, show := range []string{ShowRestock, ShowUncounted} {
		if found, n, err := repo.Search(ctx, ws.ID, ProductQuery{Show: show, Limit: 10}); err != nil || n != 0 {
			t.Errorf("%s lists the dish: %v %v", show, found, err)
		}
	}
	forSale, _, err := repo.Search(ctx, ws.ID, ProductQuery{ForSale: true, Limit: 10})
	if err != nil || len(forSale) != 1 || !forSale[0].MadeToOrder || forSale[0].SellableStock() <= 0 || forSale[0].OutOfStock() || forSale[0].OnReorderList() {
		t.Errorf("the sale page's search: %+v %v", forSale, err)
	}
	if n, err := NotCountedProducts(ctx, pool, ws.ID); err != nil || n != 0 {
		t.Errorf("not counted: %d %v", n, err)
	}
	tour, err := NewFirstSaleTourRepository(pool).Get(ctx, ws.ID, ws.CreatedBy)
	if err != nil || tour.StockProduct != 0 {
		t.Errorf("first-sale tour asks to stock a dish: %+v %v", tour, err)
	}

	// Setting its stock on the product page is refused.
	if _, err := products.(*productRepository).SetStockOnce(ctx, ws.ID, dish.ID, 5, "dish-set-stock-key-1", time.Time{}, domain.StockCounted, "", actor); !errors.Is(err, ErrStockNotTracked) {
		t.Errorf("set stock on a dish: %v", err)
	}

	// Bulk publish counts it as ready with stock, and the store's Aum index
	// as ready to order.
	if _, err := pool.Exec(ctx, `UPDATE products SET online_pickup = true, online_price = 9 WHERE id = $1`, dish.ID); err != nil {
		t.Fatal(err)
	}
	counts, err := CountPublishing(ctx, pool, ws.ID)
	if err != nil || counts.Ready != 1 || counts.ReadyNoStock != 0 {
		t.Errorf("publish counts: %+v %v", counts, err)
	}

	// A tracked product at 0 that somebody counted is still to restock, and
	// the dish is still not: the rules are per product.
	gum, err := products.Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "G1", Name: "Gum", Unit: "each", Price: 1, Cost: 0.5,
		Status: domain.ProductStatusActive, CountedZero: true}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if totals, err = repo.Totals(ctx, ws.ID); err != nil || totals.Restock != 1 || totals.OutOfStock != 1 {
		t.Errorf("totals with a counted empty product: %+v %v", totals, err)
	}
	tour, err = NewFirstSaleTourRepository(pool).Get(ctx, ws.ID, ws.CreatedBy)
	if err != nil || tour.StockProduct != 0 {
		t.Errorf("the dish can be sold, so nothing needs stock first: %+v %v (gum %d)", tour, err, gum.ID)
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET sold_out = true WHERE id = $1`, dish.ID); err != nil {
		t.Fatal(err)
	}
	if counts, err = CountPublishing(ctx, pool, ws.ID); err != nil || counts.ReadyNoStock != 2 {
		t.Errorf("publish counts with the dish sold out: %+v %v", counts, err)
	}
}

// Import 2 never gives a dish stock: a row that would is left as it is,
// even when the product became a dish after the file was checked.
func TestImportLeavesDishStockAlone(t *testing.T) {
	stock := domain.ImportChange{Stock: &[2]int64{0, 5}}
	if (figures{stock: 0, madeToOrder: true}).are(stock, 0) {
		t.Error("an import would set a dish's stock")
	}
	if !(figures{stock: 0}).are(stock, 0) {
		t.Error("a tracked product's stock change is refused")
	}
	if !(figures{price: 900, madeToOrder: true}).are(domain.ImportChange{Price: &[2]int64{900, 1000}}, 0) {
		t.Error("a dish's price change is refused")
	}
}

// A dish the import stocks again (#1432): its stock on record must still be
// what the owner was shown, whether it is the change's old figure or the
// figure that counts as it is.
func TestImportStocksADishAgainOnlyAsShown(t *testing.T) {
	back := &[2]bool{true, false}
	counted := int64(20)
	withCount := domain.ImportChange{MadeToOrder: back, Stock: &[2]int64{20, 5}}
	asItIs := domain.ImportChange{MadeToOrder: back, Counted: &counted}
	dish := figures{stock: 20, madeToOrder: true}
	if !dish.are(withCount, 0) || !dish.are(asItIs, 0) {
		t.Error("a dish stocked again as shown is refused")
	}
	if moved := (figures{stock: 12, madeToOrder: true}); moved.are(withCount, 0) || moved.are(asItIs, 0) {
		t.Error("a dish whose stock on record changed is stocked again")
	}
	if !(figures{stock: 5}).are(withCount, 1) || !(figures{stock: 20}).are(asItIs, 1) {
		t.Error("the undo is refused")
	}
	if (figures{stock: 4}).are(withCount, 1) || (figures{stock: 19}).are(asItIs, 1) {
		t.Error("the undo goes ahead after a sale")
	}
}
