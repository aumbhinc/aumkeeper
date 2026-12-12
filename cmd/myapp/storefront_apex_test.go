package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Shops can live directly under the app's own domain.
func TestStorefrontsUnderAppDomain(t *testing.T) {
	named := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Served-By", name+" "+r.URL.Path)
		})
	}
	h := newStorefrontHosts("https://aumkeeper.test", "aumkeeper.test", false).route(named("app"), named("shop"))
	for _, tt := range []struct{ host, path, want string }{
		{"aumkeeper.test", "/dashboard", "app /dashboard"},
		{"www.aumkeeper.test", "/", "app /"},
		{"aumkeeper.test", "/shop/corner", "shop /shop/corner"},
		{"corner.aumkeeper.test", "/", "shop /shop/corner"},
		{"corner.aumkeeper.test", "/shop/corner/cart", "shop /shop/corner/cart"},
		{"corner.aumkeeper.test", "/dashboard", ""},
		{"corner.aumkeeper.test", "/shop/other", ""},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://"+tt.host+tt.path, nil))
		if got := rec.Header().Get("X-Served-By"); got != tt.want {
			t.Errorf("%s%s: served by %q, want %q", tt.host, tt.path, got, tt.want)
		}
	}
}
