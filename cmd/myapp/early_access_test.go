package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// What a visitor reads must match early access: free, with no trial, price
// or Specialist offer.
func TestEarlyAccessPagesSellNothing(t *testing.T) {
	domain.EarlyAccess = true
	defer func() { domain.EarlyAccess = false }()
	r := render.NewRenderer(loadTemplates(t), false)
	mux := http.NewServeMux()
	mux.Handle("/", handlers.NewHomeHandler(r))
	mux.Handle("GET /features/{module}", handlers.NewFeaturesHandler(r))
	mux.Handle("GET /help", handlers.NewHelpHandler(r))
	for _, path := range []string{"/", "/features/orders", "/features/products", "/features/customers", "/features/staff", "/help"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(strings.ToLower(body), "early access") {
			t.Errorf("%s: status %d, no early access wording", path, rec.Code)
		}
		for _, gone := range []string{"free trial", "14 days free", "Free for 14 days", "$69", "Specialist plan", "$500 / week", "$500<small>", "pay in person"} {
			if strings.Contains(body, gone) {
				t.Errorf("%s still says %q", path, gone)
			}
		}
	}
}

func TestEarlyAccessRefusesNewPurchases(t *testing.T) {
	domain.EarlyAccess = true
	defer func() { domain.EarlyAccess = false }()
	// An empty service would fail if either request reached it.
	h := handlers.NewBillingHandler(render.NewRenderer(loadTemplates(t), false), &services.BillingService{})
	for _, path := range []string{"/billing/checkout", "/billing/order"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/billing" {
			t.Errorf("%s: %d %q", path, rec.Code, rec.Header().Get("Location"))
		}
	}
}
