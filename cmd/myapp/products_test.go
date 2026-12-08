package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/render"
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
