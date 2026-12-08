package services

import (
	"context"
	"errors"
	"math"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type fakeProductRepo struct {
	created []domain.Product
	err     error
}

func (f *fakeProductRepo) Create(_ context.Context, p domain.Product) (domain.Product, error) {
	if f.err != nil {
		return domain.Product{}, f.err
	}
	p.ID = len(f.created) + 1
	f.created = append(f.created, p)
	return p, nil
}

func (f *fakeProductRepo) List(context.Context, int) ([]domain.Product, error) { return f.created, nil }

func validProduct() domain.Product {
	return domain.Product{WorkspaceID: 1, Name: "Basmati Rice 5kg", Price: 12.99, Cost: 8.5, StockQuantity: 40, ReorderLevel: 10}
}

func TestCreateProductValidation(t *testing.T) {
	cases := map[string]func(*domain.Product){
		"name":          func(p *domain.Product) { p.Name = "   " },
		"sku spaces":    func(p *domain.Product) { p.SKU = "AB 12" },
		"neg price":     func(p *domain.Product) { p.Price = -1 },
		"nan price":     func(p *domain.Product) { p.Price = math.NaN() },
		"huge price":    func(p *domain.Product) { p.Price = 1e11 },
		"neg cost":      func(p *domain.Product) { p.Cost = -0.01 },
		"neg stock":     func(p *domain.Product) { p.StockQuantity = -1 },
		"neg reorder":   func(p *domain.Product) { p.ReorderLevel = -1 },
		"unknown state": func(p *domain.Product) { p.Status = "deleted" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p := validProduct()
			mutate(&p)
			repo := &fakeProductRepo{}
			_, err := NewProductService(repo).CreateProduct(context.Background(), p)
			if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("want ErrInvalidInput, got %v", err)
			}
			if len(repo.created) != 0 {
				t.Fatal("invalid product must not be saved")
			}
		})
	}
}

func TestCreateProductDefaultsAndNormalisation(t *testing.T) {
	p := validProduct()
	p.Name = "  Basmati Rice 5kg  "
	p.Price = 12.987
	got, err := NewProductService(&fakeProductRepo{}).CreateProduct(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.SKU, "SKU-") || got.Unit != "each" || got.Status != domain.ProductStatusActive {
		t.Fatalf("defaults not applied: %+v", got)
	}
	if got.Name != "Basmati Rice 5kg" || got.Price != 12.99 {
		t.Fatalf("not normalised: %+v", got)
	}

	p = validProduct()
	p.SKU, p.Status = " rice-5kg ", "Inactive"
	got, err = NewProductService(&fakeProductRepo{}).CreateProduct(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if got.SKU != "RICE-5KG" || got.Status != domain.ProductStatusInactive {
		t.Fatalf("given values not kept/normalised: %+v", got)
	}
}

func TestCreateProductDuplicateSKU(t *testing.T) {
	p := validProduct()
	p.SKU = "RICE-5KG"
	_, err := NewProductService(&fakeProductRepo{err: repository.ErrDuplicate}).CreateProduct(context.Background(), p)
	if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "RICE-5KG already exists") {
		t.Fatalf("want friendly duplicate error, got %v", err)
	}
}

func TestNeedsReorder(t *testing.T) {
	for _, c := range []struct {
		stock, level int
		want         bool
	}{{5, 10, true}, {10, 10, true}, {11, 10, false}, {0, 0, false}} {
		p := domain.Product{StockQuantity: c.stock, ReorderLevel: c.level}
		if p.NeedsReorder() != c.want {
			t.Errorf("stock=%d level=%d: want %v", c.stock, c.level, c.want)
		}
	}
}

// dupThenOKRepo reports a duplicate for its first `dups` inserts, then saves.
type dupThenOKRepo struct {
	dups  int
	tried []string
}

func (f *dupThenOKRepo) Create(_ context.Context, p domain.Product) (domain.Product, error) {
	f.tried = append(f.tried, p.SKU)
	if len(f.tried) <= f.dups {
		return domain.Product{}, repository.ErrDuplicate
	}
	p.ID = 1
	return p, nil
}

func (f *dupThenOKRepo) List(context.Context, int) ([]domain.Product, error) { return nil, nil }

func TestCreateProductFieldErrors(t *testing.T) {
	cases := []struct {
		name, field string
		mutate      func(*domain.Product)
	}{
		{"blank name", "name", func(p *domain.Product) { p.Name = " " }},
		{"long name", "name", func(p *domain.Product) { p.Name = strings.Repeat("é", MaxProductNameLen+1) }},
		{"long sku", "sku", func(p *domain.Product) { p.SKU = strings.Repeat("A", MaxProductSKULen+1) }},
		{"long category", "category", func(p *domain.Product) { p.Category = strings.Repeat("c", MaxProductCategoryLen+1) }},
		{"long unit", "unit", func(p *domain.Product) { p.Unit = strings.Repeat("u", MaxProductUnitLen+1) }},
		{"long description", "description", func(p *domain.Product) { p.Description = strings.Repeat("d", MaxProductDescriptionLen+1) }},
		{"sku spaces", "sku", func(p *domain.Product) { p.SKU = "AB 12" }},
		{"neg price", "price", func(p *domain.Product) { p.Price = -1 }},
		{"neg stock", "stockQuantity", func(p *domain.Product) { p.StockQuantity = -1 }},
		{"bad status", "status", func(p *domain.Product) { p.Status = "deleted" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := validProduct()
			c.mutate(&p)
			_, err := NewProductService(&fakeProductRepo{}).CreateProduct(context.Background(), p)
			var fe *FieldError
			if !errors.As(err, &fe) || fe.Field != c.field {
				t.Fatalf("want FieldError on %q, got %v", c.field, err)
			}
		})
	}
}

// Limits count characters, not bytes: 200 accented letters is allowed.
func TestCreateProductLimitCountsCharacters(t *testing.T) {
	p := validProduct()
	p.Name = strings.Repeat("é", MaxProductNameLen)
	if _, err := NewProductService(&fakeProductRepo{}).CreateProduct(context.Background(), p); err != nil {
		t.Fatalf("200-character name should be accepted: %v", err)
	}
}

func TestCreateProductDuplicateSKUIsFieldError(t *testing.T) {
	p := validProduct()
	p.SKU = "rice-5kg"
	_, err := NewProductService(&fakeProductRepo{err: repository.ErrDuplicate}).CreateProduct(context.Background(), p)
	var fe *FieldError
	if !errors.As(err, &fe) || fe.Field != "sku" || !strings.Contains(fe.Msg, "RICE-5KG") {
		t.Fatalf("want sku FieldError naming RICE-5KG, got %v", err)
	}
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatal("FieldError should match ErrInvalidInput")
	}
}

func TestGeneratedSKUFormat(t *testing.T) {
	repo := &fakeProductRepo{}
	created, err := NewProductService(repo).CreateProduct(context.Background(), validProduct())
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^SKU-[2-9A-HJKMNP-Z]{6}$`).MatchString(created.SKU) {
		t.Fatalf("generated SKU %q is not SKU- plus 6 readable characters", created.SKU)
	}
}

// A generated SKU that collides is replaced; one the user typed is not.
func TestGeneratedSKURetriesOnCollision(t *testing.T) {
	repo := &dupThenOKRepo{dups: 2}
	created, err := NewProductService(repo).CreateProduct(context.Background(), validProduct())
	if err != nil {
		t.Fatal(err)
	}
	if len(repo.tried) != 3 || created.SKU != repo.tried[2] {
		t.Fatalf("want 3 attempts ending in the saved SKU, got %v (saved %s)", repo.tried, created.SKU)
	}
	if repo.tried[0] == repo.tried[1] {
		t.Fatal("each retry should use a new SKU")
	}

	stuck := &dupThenOKRepo{dups: 100}
	_, err = NewProductService(stuck).CreateProduct(context.Background(), validProduct())
	if err == nil || errors.Is(err, ErrInvalidInput) || len(stuck.tried) != skuAttempts {
		t.Fatalf("after %d collisions want an internal error, got %v after %d tries", skuAttempts, err, len(stuck.tried))
	}

	typed := &dupThenOKRepo{dups: 1}
	p := validProduct()
	p.SKU = "RICE"
	if _, err := NewProductService(typed).CreateProduct(context.Background(), p); len(typed.tried) != 1 || err == nil {
		t.Fatal("a SKU the user typed must not be retried or replaced")
	}
}
