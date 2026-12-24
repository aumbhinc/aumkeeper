package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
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

	events    []string
	tiers     map[int][]domain.PriceTier // by pack id (0 = product)
	adjusted  []int
	setTotals []int
	stock     int
}

func (f *fakeProductRepo) find(id int) *domain.Product {
	for i := range f.created {
		if f.created[i].ID == id {
			return &f.created[i]
		}
	}
	return nil
}

func (f *fakeProductRepo) Get(_ context.Context, _, id int) (domain.Product, error) {
	if p := f.find(id); p != nil {
		return *p, nil
	}
	return domain.Product{}, repository.ErrNotFound
}

func (f *fakeProductRepo) Lookup(context.Context, int, string) (repository.CodeOwner, bool, error) {
	return repository.CodeOwner{}, false, nil
}

func (f *fakeProductRepo) Update(_ context.Context, p domain.Product, version time.Time, _ domain.User, changes []string) (domain.Product, error) {
	if f.err != nil {
		return domain.Product{}, f.err
	}
	cur := f.find(p.ID)
	if !cur.UpdatedAt.Equal(version) {
		return domain.Product{}, repository.ErrEditConflict
	}
	p.UpdatedAt = version.Add(time.Second)
	*cur = p
	f.events = append(f.events, changes...)
	return p, nil
}

func (f *fakeProductRepo) SavePack(_ context.Context, _, productID int, pk domain.Pack, _ domain.User, summary string) (domain.Pack, error) {
	if f.err != nil {
		return domain.Pack{}, f.err
	}
	p := f.find(productID)
	if pk.ID == 0 {
		pk.ID = len(p.Packs) + 100
		p.Packs = append(p.Packs, pk)
	} else {
		for i := range p.Packs {
			if p.Packs[i].ID == pk.ID {
				p.Packs[i] = pk
			}
		}
	}
	f.events = append(f.events, summary)
	return pk, nil
}

func (f *fakeProductRepo) DeletePack(_ context.Context, _, _, _ int, _ domain.User, summary string) error {
	f.events = append(f.events, summary)
	return nil
}

func (f *fakeProductRepo) SetTiers(_ context.Context, _, _, packID int, tiers []domain.PriceTier, _ domain.User, summary string) error {
	if f.tiers == nil {
		f.tiers = map[int][]domain.PriceTier{}
	}
	f.tiers[packID] = tiers
	f.events = append(f.events, summary)
	return nil
}

func (f *fakeProductRepo) AdjustStock(_ context.Context, _, _ int, change int, setTo *int, reason, note string, _ domain.User) (domain.StockMovement, error) {
	if setTo != nil {
		f.setTotals = append(f.setTotals, *setTo)
		change = *setTo - f.stock
	}
	if f.stock+change < 0 {
		return domain.StockMovement{}, &repository.ErrStockBelowZero{Available: f.stock}
	}
	f.stock += change
	f.adjusted = append(f.adjusted, change)
	return domain.StockMovement{Change: change, Balance: f.stock, Reason: reason, Note: note}, nil
}

func (f *fakeProductRepo) AdjustStockOnce(ctx context.Context, ws, id int, change int, _, reason, note string, by domain.User) (domain.StockMovement, error) {
	return f.AdjustStock(ctx, ws, id, change, nil, reason, note, by)
}

func (f *fakeProductRepo) Movements(context.Context, int, int, int) ([]domain.StockMovement, error) {
	return nil, nil
}
func (f *fakeProductRepo) Events(context.Context, int, int, int) ([]domain.ProductEvent, error) {
	return nil, nil
}
func (f *fakeProductRepo) Sales(context.Context, int, int, time.Time) (domain.ProductSales, error) {
	return domain.ProductSales{Units: 12, Revenue: 99}, nil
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

func (f *fakeProductRepo) Create(_ context.Context, p domain.Product, _ domain.User) (domain.Product, error) {
	if f.err != nil {
		return domain.Product{}, f.err
	}
	if made, _ := f.ByRequestKeys(context.Background(), p.WorkspaceID, []string{p.RequestKey}); made[p.RequestKey] != 0 {
		return *f.find(made[p.RequestKey]), nil
	}
	p.ID = len(f.created) + 1
	f.created = append(f.created, p)
	return p, nil
}

func (f *fakeProductRepo) ByRequestKeys(_ context.Context, ws int, keys []string) (map[string]int, error) {
	out := map[string]int{}
	for _, p := range f.created {
		if p.RequestKey != "" && p.WorkspaceID == ws && slices.Contains(keys, p.RequestKey) {
			out[p.RequestKey] = p.ID
		}
	}
	return out, nil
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

func (f *fakeProductRepo) CatalogCodes(ctx context.Context, ws int) (entries []repository.CatalogEntry, codes []repository.CatalogCode, err error) {
	all, err := f.List(ctx, ws)
	for _, p := range all {
		entries = append(entries, repository.CatalogEntry{ID: p.ID, SKU: p.SKU, Name: p.Name, Family: p.Family, Variant: p.Variant,
			Status: p.Status, Price: p.Price, Cost: p.Cost, Stock: p.StockQuantity})
		for _, b := range p.Barcodes {
			codes = append(codes, repository.CatalogCode{Code: b, ProductID: p.ID})
		}
		for _, pk := range p.Packs {
			for _, c := range append([]string{pk.SKU}, pk.Barcodes...) {
				if c != "" {
					codes = append(codes, repository.CatalogCode{Code: c, ProductID: p.ID, Pack: pk.Name})
				}
			}
		}
	}
	return entries, codes, err
}

func (f *fakeProductRepo) Search(ctx context.Context, ws int, _ repository.ProductQuery) ([]domain.Product, int, error) {
	out, err := f.List(ctx, ws)
	return out, len(out), err
}

func (f *fakeProductRepo) Totals(context.Context, int) (repository.ProductTotals, error) {
	return repository.ProductTotals{Total: len(f.created)}, nil
}

func (f *fakeProductRepo) Categories(context.Context, int, bool) ([]string, error) { return nil, nil }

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

func seededRepo() (*fakeProductRepo, domain.Product) {
	v := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	p := domain.Product{ID: 1, WorkspaceID: 1, SKU: "COLA", Name: "Cola", Unit: "can", Price: 1.5, Cost: 0.6,
		Status: domain.ProductStatusActive, UpdatedAt: v}
	return &fakeProductRepo{created: []domain.Product{p}, stock: 10}, p
}

func editOf(p domain.Product) ProductEdit {
	return ProductEdit{SKU: p.SKU, Name: p.Name, Brand: p.Brand, Description: p.Description, Category: p.Category,
		Unit: p.Unit, Status: p.Status, Barcodes: p.Barcodes, Price: p.Price, Cost: p.Cost, WholesalePrice: p.WholesalePrice}
}

func TestUpdateProduct(t *testing.T) {
	repo, p := seededRepo()
	svc := NewProductService(repo)
	ctx := context.Background()

	e := editOf(p)
	e.Price, e.Brand, e.Barcodes = 1.75, "Coca-Cola", []string{"049000000443, 049000000443", "5449000000996"}
	w := 1.2
	e.WholesalePrice = &w
	if _, err := svc.UpdateProduct(ctx, 1, 1, e, p.UpdatedAt, domain.User{}, false); !errors.Is(err, ErrPricesLocked) {
		t.Fatalf("member price change: %v", err)
	}
	got, err := svc.UpdateProduct(ctx, 1, 1, e, p.UpdatedAt, domain.User{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Barcodes) != 2 || got.Brand != "Coca-Cola" {
		t.Fatalf("saved: %+v", got)
	}
	want := []string{"Brand set to “Coca-Cola”", "Price $1.50 → $1.75", "Wholesale price same as retail → $1.20", "Barcodes changed to 049000000443, 5449000000996"}
	if strings.Join(repo.events, "|") != strings.Join(want, "|") {
		t.Fatalf("history: %q", repo.events)
	}

	// Saving from the old version is a conflict.
	e.Name = "Cola can"
	if _, err := svc.UpdateProduct(ctx, 1, 1, e, p.UpdatedAt, domain.User{}, true); !errors.Is(err, ErrEditConflict) {
		t.Fatalf("stale save: %v", err)
	}
	// A member may still fix the name.
	e2 := editOf(got)
	e2.Name = "Cola can"
	if _, err := svc.UpdateProduct(ctx, 1, 1, e2, got.UpdatedAt, domain.User{}, false); err != nil {
		t.Fatalf("member name change: %v", err)
	}
	e3 := editOf(got)
	e3.Barcodes = []string{"COLA"}
	var pe ProductErrors
	if _, err := svc.UpdateProduct(ctx, 1, 1, e3, got.UpdatedAt, domain.User{}, true); !errors.As(err, &pe) || pe["barcodes"] == "" {
		t.Fatalf("barcode same as SKU: %v", err)
	}
}

func TestPacksAndTiers(t *testing.T) {
	repo, _ := seededRepo()
	svc := NewProductService(repo)
	ctx := context.Background()

	if _, err := svc.SavePack(ctx, 1, 1, PackInput{Units: 6, Price: 7.99}, domain.User{}, false); !errors.Is(err, ErrPricesLocked) {
		t.Fatalf("member pack: %v", err)
	}
	var pe ProductErrors
	if _, err := svc.SavePack(ctx, 1, 1, PackInput{Units: 1, Price: 1}, domain.User{}, true); !errors.As(err, &pe) || pe["units"] == "" {
		t.Fatalf("pack of 1: %v", err)
	}
	pk, err := svc.SavePack(ctx, 1, 1, PackInput{Units: 24, Price: 28, Barcodes: []string{"12345"}, Active: true}, domain.User{}, true)
	if err != nil || pk.Name != "Pack of 24" || repo.events[0] != "Added Pack of 24 (24 can) at $28.00" {
		t.Fatalf("add pack: %+v %v %q", pk, err, repo.events)
	}

	tiers, err := ParseTiers("24+ 1.25\n10: 1.40")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetTiers(ctx, 1, 1, 0, tiers, domain.User{}, true); err != nil {
		t.Fatal(err)
	}
	if got := repo.tiers[0]; len(got) != 2 || got[0].MinQty != 10 || FormatTiers(got) != "10+ 1.40\n24+ 1.25" {
		t.Fatalf("tiers: %+v", got)
	}
	for _, bad := range []string{"10+ 1.60", "10+ 1.40\n24+ 1.45", "1+ 1.00", "10+ 1.2\n10+ 1.1"} {
		tt, _ := ParseTiers(bad)
		if err := svc.SetTiers(ctx, 1, 1, 0, tt, domain.User{}, true); !errors.As(err, &pe) {
			t.Errorf("%q should be refused, got %v", bad, err)
		}
	}
	if _, err := ParseTiers("ten for 1"); err == nil {
		t.Error("unreadable tiers should fail")
	}
}

func TestAdjustStock(t *testing.T) {
	repo, _ := seededRepo()
	svc := NewProductService(repo)
	ctx := context.Background()
	if _, err := svc.AdjustStock(ctx, 1, 1, StockChange{Reason: domain.StockReceived, Quantity: 24}, domain.User{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AdjustStock(ctx, 1, 1, StockChange{Reason: domain.StockDamaged, Quantity: 4}, domain.User{}); err != nil {
		t.Fatal(err)
	}
	m, err := svc.AdjustStock(ctx, 1, 1, StockChange{Reason: domain.StockCounted, Quantity: 25}, domain.User{})
	if err != nil || m.Balance != 25 || strings.Join(strings.Fields(fmt.Sprint(repo.adjusted)), ",") != "[24,-4,-5]" {
		t.Fatalf("adjustments: %v %+v %v", err, m, repo.adjusted)
	}
	var pe ProductErrors
	for name, c := range map[string]StockChange{
		"too many out":        {Reason: domain.StockDamaged, Quantity: 99},
		"no reason":           {Quantity: 1},
		"zero received":       {Reason: domain.StockReceived},
		"correction, no note": {Reason: domain.StockCorrection, Quantity: 3},
		"negative":            {Reason: domain.StockCounted, Quantity: -1},
	} {
		if _, err := svc.AdjustStock(ctx, 1, 1, c, domain.User{}); !errors.As(err, &pe) {
			t.Errorf("%s: want a form error, got %v", name, err)
		}
	}
}
