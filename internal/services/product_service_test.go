package services

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type fakeProductRepo struct {
	created []domain.Product
	err     error
	images  map[int]domain.ProductImage
}

func (f *fakeProductRepo) SetImage(_ context.Context, img domain.ProductImage) (domain.ProductImage, error) {
	for _, p := range f.created {
		if p.ID == img.ProductID && p.WorkspaceID == img.WorkspaceID {
			if f.images == nil {
				f.images = map[int]domain.ProductImage{}
			}
			f.images[img.ProductID] = img
			return img, nil
		}
	}
	return domain.ProductImage{}, repository.ErrNotFound
}

func (f *fakeProductRepo) Image(_ context.Context, ws, id int) (domain.ProductImage, error) {
	if img, ok := f.images[id]; ok && img.WorkspaceID == ws {
		return img, nil
	}
	return domain.ProductImage{}, repository.ErrNotFound
}

func (f *fakeProductRepo) Thumb(_ context.Context, ws, id int) ([]byte, time.Time, error) {
	if img, ok := f.images[id]; ok && img.WorkspaceID == ws {
		return img.Thumb, img.UpdatedAt, nil
	}
	return nil, time.Time{}, repository.ErrNotFound
}

func (f *fakeProductRepo) SetThumb(_ context.Context, ws, id int, savedAt time.Time, thumb []byte) error {
	if img, ok := f.images[id]; ok && img.WorkspaceID == ws && img.UpdatedAt.Equal(savedAt) {
		img.Thumb = thumb
		f.images[id] = img
	}
	return nil
}

func (f *fakeProductRepo) DeleteImage(_ context.Context, ws, id int) error {
	if img, ok := f.images[id]; ok && img.WorkspaceID == ws {
		delete(f.images, id)
		return nil
	}
	return repository.ErrNotFound
}

func (f *fakeProductRepo) Create(_ context.Context, p domain.Product) (domain.Product, error) {
	if f.err != nil {
		return domain.Product{}, f.err
	}
	p.ID = len(f.created) + 1
	f.created = append(f.created, p)
	return p, nil
}

func (f *fakeProductRepo) List(_ context.Context, ws int) ([]domain.Product, error) {
	var out []domain.Product
	for _, p := range f.created {
		if p.WorkspaceID == ws || p.WorkspaceID == 0 {
			out = append(out, p)
		}
	}
	return out, nil
}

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
