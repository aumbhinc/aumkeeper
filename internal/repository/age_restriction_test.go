package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestValidMinAge(t *testing.T) {
	for age, want := range map[int]bool{0: false, 17: false, 18: true, 19: true, 21: true, 22: false, -21: false} {
		if got := ValidMinAge(age); got != want {
			t.Errorf("ValidMinAge(%d) = %v, want %v", age, got, want)
		}
	}
}

// Integration (#1164): an age-restricted product never reaches the online
// store or an online order, and restricting one store's product changes
// nothing in another store. Runs only when TEST_DATABASE_URL points at a
// disposable database. Synthetic data only.
func TestAgeRestrictedProductsStayOfflineIntegration(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, fmt.Sprintf("age-restricted-%d@example.com", run))
	other := newWorkspace(t, ctx, pool, fmt.Sprintf("age-restricted-other-%d@example.com", run))
	slug := fmt.Sprintf("age-restricted-%d", run)

	products := NewProductRepository(New(pool))
	create := func(wsID int, sku, name string) domain.Product {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: wsID, SKU: fmt.Sprintf("%s-%d", sku, run), Name: name, Price: 9.50, StockQuantity: 20, Status: domain.ProductStatusActive}, domain.User{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	online := func(id int) bool {
		t.Helper()
		var published bool
		if err := pool.QueryRow(ctx, `SELECT online_published FROM products WHERE id=$1`, id).Scan(&published); err != nil {
			t.Fatal(err)
		}
		return published
	}
	age := func(v int) *int { return &v }

	vape := create(ws.ID, "AGE-VAPE", "Vape pen")
	soda := create(ws.ID, "AGE-SODA", "Soda")
	cigars := create(ws.ID, "AGE-CIGAR", "Cigars")
	otherVape := create(other.ID, "AGE-VAPE", "Vape pen")

	// Out-of-range ages are refused before the database.
	if err := SetProductMinAge(ctx, pool, ws.ID, vape.ID, age(17)); !errors.Is(err, ErrInvalidMinAge) {
		t.Fatalf("age 17: got %v", err)
	}
	// Another store's ID changes nothing here, and the reverse.
	if err := SetProductMinAge(ctx, pool, ws.ID, otherVape.ID, age(21)); err == nil {
		t.Fatal("restricting another workspace's product must fail")
	}
	if got, err := ProductMinAge(ctx, pool, other.ID, otherVape.ID); err != nil || got != nil {
		t.Fatalf("other workspace's product: %v, %v", got, err)
	}

	// Restricting a published product takes it offline in the same step.
	if err := SaveOnlinePublishing(ctx, pool, ws.ID, vape.ID, OnlinePublishing{Published: true, PriceCents: 950, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	if err := SetProductMinAge(ctx, pool, ws.ID, vape.ID, age(21)); err != nil {
		t.Fatal(err)
	}
	if online(vape.ID) {
		t.Fatal("a restricted product must be taken offline")
	}
	if got, err := ProductMinAge(ctx, pool, ws.ID, vape.ID); err != nil || got == nil || *got != 21 {
		t.Fatalf("min age: %v, %v", got, err)
	}

	// It cannot be published again, one by one, in bulk or with the catalog.
	if err := SaveOnlinePublishing(ctx, pool, ws.ID, vape.ID, OnlinePublishing{Published: true, PriceCents: 950, Pickup: true}); !errors.Is(err, ErrAgeRestrictedOnline) {
		t.Fatalf("publish restricted: got %v", err)
	}
	if err := SetProductMinAge(ctx, pool, ws.ID, cigars.ID, age(18)); err != nil {
		t.Fatal(err)
	}
	if n, err := PublishProducts(ctx, pool, ws.ID, []int{vape.ID, cigars.ID}); err != nil || n.Added != 0 {
		t.Fatalf("PublishProducts restricted: %+v, %v", n, err)
	}
	if n, err := PublishCatalog(ctx, pool, ws.ID); err != nil || n.Added != 1 {
		t.Fatalf("PublishCatalog should add only the soda: %+v, %v", n, err)
	}
	if !online(soda.ID) || online(vape.ID) || online(cigars.ID) {
		t.Fatal("only the unrestricted product should be online")
	}
	// The other store's product is untouched by any of this.
	if online(otherVape.ID) {
		t.Fatal("another workspace's product must not be published")
	}

	// Online ordering: the soda orders; once the owner restricts it, an
	// order for it is refused and nothing is placed.
	if _, err := pool.Exec(ctx, `INSERT INTO storefronts (workspace_id, slug, display_name, enabled, pickup_address) VALUES ($1, $2, 'Age Restricted', true, '12 Main St')`, ws.ID, slug); err != nil {
		t.Fatal(err)
	}
	pickup := func(token string) GuestPickup {
		return GuestPickup{
			WorkspaceID: ws.ID, Slug: slug, Name: "Test Shopper", Email: fmt.Sprintf("shopper-%d@example.com", run), Phone: "555-0100",
			Token: strings.Repeat(token, 40), ExpectedCents: 950, UnitPrices: []int64{950},
			Items: []domain.OrderItem{{ProductID: soda.ID, Quantity: 1}},
		}
	}
	if _, err := CreateGuestPickup(ctx, pool, pickup("a")); err != nil {
		t.Fatalf("unrestricted online order: %v", err)
	}
	if err := SetProductMinAge(ctx, pool, ws.ID, soda.ID, age(21)); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateGuestPickup(ctx, pool, pickup("b")); !errors.Is(err, ErrAgeRestrictedOnline) {
		t.Fatalf("restricted online order: got %v", err)
	}
	var orders int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM orders WHERE workspace_id=$1`, ws.ID).Scan(&orders); err != nil || orders != 1 {
		t.Fatalf("orders placed: %d, %v", orders, err)
	}

	// Clearing the restriction does not republish the product.
	if err := SetProductMinAge(ctx, pool, ws.ID, soda.ID, nil); err != nil {
		t.Fatal(err)
	}
	if online(soda.ID) {
		t.Fatal("clearing a restriction must not publish the product")
	}
}

// Integration (#1164, binding note from the #1207 review): Go Online
// publishes every active product in one tap, so it must leave an
// age-restricted product offline instead of tripping
// products_age_restricted_offline and refusing the whole store. The product
// page and the owner's share links never list it either.
func TestGoOnlineSkipsAgeRestrictedIntegration(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, fmt.Sprintf("go-online-age-%d@example.com", run))
	products := NewProductRepository(New(pool))
	create := func(sku, name string) domain.Product {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: fmt.Sprintf("%s-%d", sku, run), Name: name, Price: 9.50, StockQuantity: 20, Status: domain.ProductStatusActive}, domain.User{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	vape := create("GO-VAPE", "Vape pen")
	soda := create("GO-SODA", "Soda")
	age := 21
	if err := SetProductMinAge(ctx, pool, ws.ID, vape.ID, &age); err != nil {
		t.Fatal(err)
	}

	res, err := GoOnline(ctx, pool, ws.ID)
	if err != nil {
		t.Fatalf("Go Online with an age-restricted product: %v", err)
	}
	if res.ProductsShown != 1 {
		t.Fatalf("products shown = %d, want 1 (the soda only)", res.ProductsShown)
	}
	var vapeOnline, sodaOnline bool
	if err := pool.QueryRow(ctx, `SELECT (SELECT online_published FROM products WHERE id=$1), (SELECT online_published FROM products WHERE id=$2)`, vape.ID, soda.ID).Scan(&vapeOnline, &sodaOnline); err != nil {
		t.Fatal(err)
	}
	if vapeOnline || !sodaOnline {
		t.Fatalf("online: vape=%t soda=%t; want only the soda", vapeOnline, sodaOnline)
	}

	store := Storefront{WorkspaceID: ws.ID, Slug: res.Slug}
	if _, err := PublicProductByID(ctx, pool, store, vape.ID); err == nil {
		t.Fatal("the restricted product must have no public page")
	}
	if _, err := PublicProductByID(ctx, pool, store, soda.ID); err != nil {
		t.Fatalf("soda page: %v", err)
	}
	links, err := StoreProductLinks(ctx, pool, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].ID != soda.ID {
		t.Fatalf("share links %+v; want the soda only", links)
	}
}
