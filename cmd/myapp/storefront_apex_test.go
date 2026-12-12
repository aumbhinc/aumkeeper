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

	// Reserved names under the domain redirect to the app's own host.
	for _, host := range []string{"www.aumkeeper.test", "admin.aumkeeper.test"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://"+host+"/pricing?x=1", nil))
		if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != "https://aumkeeper.test/pricing?x=1" {
			t.Errorf("%s: got %d to %q, want a redirect to the app host", host, rec.Code, rec.Header().Get("Location"))
		}
	}
}
