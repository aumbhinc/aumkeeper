package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCommercePreviewSecurity(t *testing.T) {
	for name, h := range map[string]http.Handler{
		"storefront": NewPublicStorefrontHandler(nil, false),
		"checkout":   NewGuestCheckoutHandler(nil),
	} {
		t.Run(name, func(t *testing.T) {
			for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodGet, http.MethodHead} {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(method, "/shop/example", nil))
				want := http.StatusMethodNotAllowed
				if method == http.MethodGet || method == http.MethodHead {
					want = http.StatusServiceUnavailable
				}
				if rec.Code != want {
					t.Fatalf("%s: got %d want %d", method, rec.Code, want)
				}
				if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Security-Policy") == "" {
					t.Fatal("missing preview security headers")
				}
			}
		})
	}
}
