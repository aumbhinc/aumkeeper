package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestProductsPageWithoutDB(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	rec := httptest.NewRecorder()
	handlers.NewProductsHandler(r, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/products", nil))
	if !strings.Contains(rec.Body.String(), "Product list is unavailable") {
		t.Error("products page should explain the list is unavailable without a DB")
	}
}

// Bad numbers must come back as field errors (422) with the user's input
// kept, never be saved as 0. These fail before the service is called.
func TestAddProductRejectsBadNumbers(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	form := url.Values{"name": {"Rice"}, "price": {"12,99"}, "stockQuantity": {"1.5"}}
	req := httptest.NewRequest(http.MethodPost, "/addproduct", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handlers.NewAddProductHandler(r, nil).ServeHTTP(rec, req)

	body := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422", rec.Code)
	}
	for _, want := range []string{"Enter an amount such as 12.50", "Enter a whole number", `value="12,99"`, `value="Rice"`} {
		if !strings.Contains(body, want) {
			t.Errorf("response missing %q", want)
		}
	}
}

// memProductRepo is an in-memory catalog that enforces unique SKUs per
// workspace, like the database index.
type memProductRepo struct{ saved []domain.Product }

func (m *memProductRepo) Create(_ context.Context, p domain.Product) (domain.Product, error) {
	for _, s := range m.saved {
		if s.WorkspaceID == p.WorkspaceID && s.SKU == p.SKU {
			return domain.Product{}, repository.ErrDuplicate
		}
	}
	p.ID = len(m.saved) + 1
	m.saved = append(m.saved, p)
	return p, nil
}

func (m *memProductRepo) List(context.Context, int) ([]domain.Product, error) { return m.saved, nil }

// postAddProduct submits the add product form as a user of workspace 7.
func postAddProduct(t *testing.T, repo *memProductRepo, body string) *httptest.ResponseRecorder {
	t.Helper()
	h := handlers.NewAddProductHandler(render.NewRenderer(loadTemplates(t), false), services.NewProductService(repo))
	req := httptest.NewRequest(http.MethodPost, "/addproduct", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(handlers.WithAccount(req.Context(), domain.Account{Workspace: &domain.Workspace{ID: 7}}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAddProductSavesAndRedirects(t *testing.T) {
	repo := &memProductRepo{}
	form := url.Values{"name": {" Basmati Rice "}, "sku": {"rice-5kg"}, "price": {"$12.999"}, "stockQuantity": {"40"}, "status": {"active"}}
	rec := postAddProduct(t, repo, form.Encode())

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/products" {
		t.Fatalf("status %d location %q, want 303 to /products", rec.Code, rec.Header().Get("Location"))
	}
	if len(repo.saved) != 1 {
		t.Fatalf("saved %d products, want 1", len(repo.saved))
	}
	got := repo.saved[0]
	if got.WorkspaceID != 7 || got.SKU != "RICE-5KG" || got.Name != "Basmati Rice" || got.Price != 13 || got.StockQuantity != 40 {
		t.Fatalf("saved %+v", got)
	}
}

func TestAddProductDuplicateSKUShownOnField(t *testing.T) {
	repo := &memProductRepo{saved: []domain.Product{{ID: 1, WorkspaceID: 7, SKU: "RICE-5KG"}}}
	rec := postAddProduct(t, repo, url.Values{"name": {"Rice again"}, "sku": {"rice-5kg"}}.Encode())

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`id="sku" name="sku" maxlength="64" value="rice-5kg" class="invalid"`,
		"A product with SKU RICE-5KG already exists.",
		`value="Rice again"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("response missing %q", want)
		}
	}
	if len(repo.saved) != 1 {
		t.Fatal("duplicate must not be saved")
	}
}

// The browser's maxlength is not a defence: the server checks too.
func TestAddProductRejectsOverlongName(t *testing.T) {
	repo := &memProductRepo{}
	rec := postAddProduct(t, repo, url.Values{"name": {strings.Repeat("x", 201)}}.Encode())
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Product name must be 200 characters or fewer.") {
		t.Fatalf("status %d, want 422 with a name error", rec.Code)
	}
	if len(repo.saved) != 0 {
		t.Fatal("overlong product must not be saved")
	}
}

func TestAddProductRejectsHugeBody(t *testing.T) {
	repo := &memProductRepo{}
	rec := postAddProduct(t, repo, url.Values{"name": {"Rice"}, "description": {strings.Repeat("d", 1<<20)}}.Encode())
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", rec.Code)
	}
	if len(repo.saved) != 0 {
		t.Fatal("oversized request must not be saved")
	}
}

func TestAddProductGeneratesSKU(t *testing.T) {
	repo := &memProductRepo{}
	rec := postAddProduct(t, repo, url.Values{"name": {"Rice"}}.Encode())
	if rec.Code != http.StatusSeeOther || len(repo.saved) != 1 || !strings.HasPrefix(repo.saved[0].SKU, "SKU-") || len(repo.saved[0].SKU) != 10 {
		t.Fatalf("status %d, saved %+v", rec.Code, repo.saved)
	}
}
