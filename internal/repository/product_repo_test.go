package repository

import (
	"context"
	"errors"
	"os"
	"testing"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration test: runs only when TEST_DATABASE_URL points at a disposable
// database with migrations applied. Never point it at production.
func TestProductRepositoryIntegration(t *testing.T) {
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

	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")

	repo := NewProductRepository(New(pool))
	p := domain.Product{
		WorkspaceID: ws.ID,
		SKU:         "RICE-5KG", Name: "Basmati Rice 5kg", Description: "Long grain",
		Category: "Grocery", Unit: "bag", Price: 12.99, Cost: 8.5,
		StockQuantity: 40, ReorderLevel: 10, Status: domain.ProductStatusActive,
	}
	created, err := repo.Create(ctx, p, domain.User{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.ID == 0 || created.CreatedAt.IsZero() {
		t.Fatalf("id/timestamps not returned: %+v", created)
	}

	if _, err := repo.Create(ctx, p, domain.User{}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate SKU: want ErrDuplicate, got %v", err)
	}

	// Another workspace may use the same SKU, and does not see ours.
	q := p
	q.WorkspaceID = other.ID
	if _, err := repo.Create(ctx, q, domain.User{}); err != nil {
		t.Fatalf("same SKU in another workspace: %v", err)
	}
	if l, err := repo.List(ctx, other.ID); err != nil || len(l) != 1 {
		t.Fatalf("other workspace list: %v %d", err, len(l))
	}

	p.SKU, p.Name = "ATTA-10KG", "Atta Flour 10kg"
	if _, err := repo.Create(ctx, p, domain.User{}); err != nil {
		t.Fatalf("create second: %v", err)
	}

	list, err := repo.List(ctx, ws.ID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 || list[0].Name != "Atta Flour 10kg" || list[1].SKU != "RICE-5KG" {
		t.Fatalf("unexpected list order/content: %+v", list)
	}
	if list[1].Price != 12.99 || list[1].Cost != 8.5 || list[1].StockQuantity != 40 {
		t.Fatalf("numeric round-trip failed: %+v", list[1])
	}

	p.SKU, p.Price = "BAD-1", -1
	if _, err := repo.Create(ctx, p, domain.User{}); err == nil {
		t.Fatal("database CHECK should reject a negative price")
	}
}

func TestProductFamilyIsolation(t *testing.T) {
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
	a := newWorkspace(t, ctx, pool, "master-a@example.com")
	b := newWorkspace(t, ctx, pool, "master-b@example.com")
	repo := NewProductRepository(New(pool))
	p := domain.Product{WorkspaceID: a.ID, SKU: "A1", Name: "Tea", Status: "active", Unit: "each", StockQuantity: 8, ProductMaster: domain.ProductMaster{Family: "Tea", Variant: "Green", Manufacturer: "Tea Co", PartNumber: "0004", Attributes: map[string]string{"Size": "100 g"}}}
	first, err := repo.Create(ctx, p, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	p.SKU, p.Family, p.Variant = "A2", "tea", "GREEN"
	if _, err := repo.Create(ctx, p, domain.User{}); !errors.Is(err, ErrVariantTaken) {
		t.Fatalf("duplicate: %v", err)
	}
	p.WorkspaceID = b.ID
	other, err := repo.Create(ctx, p, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE products SET family_id=(SELECT family_id FROM products WHERE id=$1) WHERE id=$2", first.ID, other.ID); err == nil {
		t.Fatal("cross-workspace family allowed")
	}
	p.WorkspaceID, p.Variant = a.ID, "Black"
	second, err := repo.Create(ctx, p, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	second.Variant = "green"
	if _, err := repo.Update(ctx, second, second.UpdatedAt, domain.User{}, nil); !errors.Is(err, ErrVariantTaken) {
		t.Fatalf("duplicate edit: %v", err)
	}
	second.Variant = "White"
	if _, err := repo.Update(ctx, second, second.UpdatedAt, domain.User{}, []string{"Changed variant"}); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, a.ID, second.ID)
	if err != nil || got.Family != "Tea" || got.Variant != "White" || got.PartNumber != "0004" || got.Attributes["Size"] != "100 g" || got.StockQuantity != 8 {
		t.Fatalf("round trip: %+v %v", got, err)
	}
}
