package repository

import (
	"context"
	"errors"
	"os"
	"testing"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration test: requires a disposable migrated PostgreSQL database.
// CI supplies TEST_DATABASE_URL. Never target a live or production database.
func TestTenantIsolationProductsCustomersAndStock(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}

	owner := newWorkspace(t, ctx, pool, "isolation-a@example.test")
	other := newWorkspace(t, ctx, pool, "isolation-b@example.test")
	products := NewProductRepository(New(pool))
	customers := NewCustomerRepository(New(pool))

	secretProduct, err := products.Create(ctx, domain.Product{
		WorkspaceID: owner.ID,
		SKU:         "ISOLATION-A", Name: "Tenant A secret stock",
		Category: "Grocery", Unit: "each",
		Price: 12, Cost: 5, StockQuantity: 10,
		Status: domain.ProductStatusActive,
	}, domain.User{})
	if err != nil {
		t.Fatalf("create owner product: %v", err)
	}
	secretCustomer, err := customers.Create(ctx, domain.Customer{
		WorkspaceID: owner.ID, Company: "Tenant A private customer",
		Email: "secret@example.test", Status: "active",
	})
	if err != nil {
		t.Fatalf("create owner customer: %v", err)
	}

	if _, err := products.Get(ctx, other.ID, secretProduct.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace product Get: got %v, want ErrNotFound", err)
	}
	if _, err := customers.Get(ctx, other.ID, secretCustomer.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace customer Get: got %v, want ErrNotFound", err)
	}

	if _, err := products.AdjustStock(ctx, other.ID, secretProduct.ID, -1, nil,
		domain.StockCorrection, "unauthorized attempt", domain.User{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace stock mutation: got %v, want ErrNotFound", err)
	}
	if movements, err := products.Movements(ctx, other.ID, secretProduct.ID, 100); err != nil || len(movements) != 0 {
		t.Errorf("other workspace stock movements leaked: got %v, err %v", movements, err)
	}

	hijack := secretCustomer
	hijack.WorkspaceID = other.ID
	hijack.Company = "Attacker changed this"
	if _, err := customers.Update(ctx, hijack); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace customer mutation: got %v, want ErrNotFound", err)
	}
	if err := customers.Delete(ctx, other.ID, secretCustomer.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace customer deletion: got %v, want ErrNotFound", err)
	}

	unchangedProduct, err := products.Get(ctx, owner.ID, secretProduct.ID)
	if err != nil || unchangedProduct.StockQuantity != 10 {
		t.Errorf("owner product changed after intrusion attempt: %+v, err %v", unchangedProduct, err)
	}
	unchangedCustomer, err := customers.Get(ctx, owner.ID, secretCustomer.ID)
	if err != nil || unchangedCustomer.Company != secretCustomer.Company {
		t.Errorf("owner customer changed after intrusion attempt: %+v, err %v", unchangedCustomer, err)
	}

	for _, id := range []int{owner.ID, other.ID} {
		list, err := products.List(ctx, id)
		if err != nil {
			t.Fatalf("product List workspace %d: %v", id, err)
		}
		want := 0
		if id == owner.ID {
			want = 1
		}
		if len(list) != want {
			t.Errorf("workspace %d product list size %d, want %d", id, len(list), want)
		}
		cust, err := customers.List(ctx, id)
		if err != nil {
			t.Fatalf("customer List workspace %d: %v", id, err)
		}
		if len(cust) != want {
			t.Errorf("workspace %d customer list size %d, want %d", id, len(cust), want)
		}
	}
}
