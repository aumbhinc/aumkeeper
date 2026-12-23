package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

type fakeCustomLookup struct {
	mu    sync.Mutex
	slugs map[string]string
	err   error
	calls map[string]int
}

func (f *fakeCustomLookup) lookup(_ context.Context, host string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[host]++
	if f.err != nil {
		return "", false, f.err
	}
	slug, ok := f.slugs[host]
	return slug, ok, nil
}

func customHostsHandler(f *fakeCustomLookup) http.Handler {
	named := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Served-By", name+" "+r.URL.Path)
		})
	}
	hosts := newStorefrontHosts("https://aumkeeper.test", "shops.aumkeeper.test", false).withCustomHosts(f.lookup)
	return hosts.route(named("app"), named("shop"))
}

func TestStorefrontCustomHostRouting(t *testing.T) {
	f := &fakeCustomLookup{slugs: map[string]string{
		"www.corner-grocery.com": "corner",
		"bakery.example.org":     "bakery",
	}}
	h := customHostsHandler(f)
	for _, tt := range []struct {
		method, host, path string
		header             map[string]string
		code               int
		want               string
	}{
		// Two shops, each on its own domain, see only their own pages.
		{"GET", "www.corner-grocery.com", "/", nil, 200, "shop /shop/corner"},
		{"GET", "www.corner-grocery.com", "/shop/corner/cart", nil, 200, "shop /shop/corner/cart"},
		{"POST", "www.corner-grocery.com", "/shop/corner/cart/checkout", nil, 200, "shop /shop/corner/cart/checkout"},
		{"GET", "www.corner-grocery.com", "/shop/corner/photo/1", nil, 200, "shop /shop/corner/photo/1"},
		{"GET", "www.corner-grocery.com", storefrontStylesheet, nil, 200, "shop " + storefrontStylesheet},
		{"GET", "bakery.example.org", "/", nil, 200, "shop /shop/bakery"},
		{"GET", "bakery.example.org:443", "/shop/bakery/order", nil, 200, "shop /shop/bakery/order"},
		// One shop's domain never serves another shop or the app.
		{"GET", "www.corner-grocery.com", "/shop/bakery", nil, 404, ""},
		{"GET", "www.corner-grocery.com", "/dashboard", nil, 404, ""},
		{"GET", "www.corner-grocery.com", "/static/css/auth.css", nil, 404, ""},
		{"POST", "www.corner-grocery.com", "/", nil, 404, ""},
		// Unknown hosts are not found.
		{"GET", "unknown.example.net", "/", nil, 404, ""},
		{"GET", "unknown.example.net", "/dashboard", nil, 404, ""},
		// X-Forwarded-Host never selects a shop.
		{"GET", "unknown.example.net", "/", map[string]string{"X-Forwarded-Host": "www.corner-grocery.com"}, 404, ""},
		{"GET", "aumkeeper.test", "/", map[string]string{"X-Forwarded-Host": "www.corner-grocery.com"}, 200, "app /"},
		{"GET", "www.corner-grocery.com", "/", map[string]string{"X-Forwarded-Host": "bakery.example.org"}, 200, "shop /shop/corner"},
		// AumKeeper's own hosts, IPs and fly.dev names keep their behaviour.
		{"GET", "aumkeeper.test", "/dashboard", nil, 200, "app /dashboard"},
		{"GET", "corner.shops.aumkeeper.test", "/", nil, 200, "shop /shop/corner"},
		{"GET", "aumkeeper.fly.dev", "/healthz", nil, 200, "app /healthz"},
		{"GET", "10.0.0.5:8080", "/healthz", nil, 200, "app /healthz"},
	} {
		t.Run(tt.method+" "+tt.host+tt.path, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "https://"+tt.host+tt.path, nil)
			for k, v := range tt.header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.code || rec.Header().Get("X-Served-By") != tt.want {
				t.Fatalf("got %d served by %q, want %d %q", rec.Code, rec.Header().Get("X-Served-By"), tt.code, tt.want)
			}
		})
	}
	for _, host := range []string{"aumkeeper.test", "corner.shops.aumkeeper.test", "aumkeeper.fly.dev", "10.0.0.5"} {
		if f.calls[host] != 0 {
			t.Errorf("looked up AumKeeper host %q", host)
		}
	}
}

func TestStorefrontCustomHostLookupError(t *testing.T) {
	f := &fakeCustomLookup{err: errors.New("database down")}
	h := customHostsHandler(f)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://www.corner-grocery.com/", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Served-By") != "" {
		t.Fatalf("got %d, Cache-Control %q, served by %q; want 503 no-store", rec.Code, rec.Header().Get("Cache-Control"), rec.Header().Get("X-Served-By"))
	}
	// Errors are not cached: the next request asks again.
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "https://www.corner-grocery.com/", nil))
	if f.calls["www.corner-grocery.com"] != 2 {
		t.Fatalf("lookups = %d, want 2", f.calls["www.corner-grocery.com"])
	}
}

func TestStorefrontCustomHostsDisabled(t *testing.T) {
	named := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Header().Set("X-Served-By", "app") })
	h := newStorefrontHosts("https://aumkeeper.test", "shops.aumkeeper.test", false).withCustomHosts(nil).route(named, named)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://www.corner-grocery.com/shop/corner", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for a shop path on an unknown host", rec.Code)
	}
}

func TestCustomHostsCache(t *testing.T) {
	f := &fakeCustomLookup{slugs: map[string]string{"shop.example.com": "corner"}}
	c := newCustomHosts(f.lookup)
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	ctx := context.Background()

	check := func(host, wantSlug string, wantOK bool, wantCalls int) {
		t.Helper()
		slug, ok, err := c.resolve(ctx, host)
		if err != nil || slug != wantSlug || ok != wantOK {
			t.Fatalf("resolve(%q) = %q, %v, %v", host, slug, ok, err)
		}
		if f.calls[host] != wantCalls {
			t.Fatalf("resolve(%q): %d lookups, want %d", host, f.calls[host], wantCalls)
		}
	}

	check("shop.example.com", "corner", true, 1)
	check("missing.example.com", "", false, 1)
	now = now.Add(9 * time.Second)
	check("shop.example.com", "corner", true, 1) // positive hit cached
	check("missing.example.com", "", false, 1)   // negative hit cached
	now = now.Add(2 * time.Second)
	check("missing.example.com", "", false, 2) // negative expired after 10s
	check("shop.example.com", "corner", true, 1)

	// The domain is removed: it stops serving once the 30s entry expires.
	f.mu.Lock()
	delete(f.slugs, "shop.example.com")
	f.mu.Unlock()
	now = now.Add(20 * time.Second)
	check("shop.example.com", "", false, 2)

	// The cache stays bounded.
	for i := 0; i < customHostCacheMax+10; i++ {
		if _, _, err := c.resolve(ctx, "h"+strconv.Itoa(i)+".example.com"); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(c.entries); n > customHostCacheMax {
		t.Fatalf("cache holds %d entries, max %d", n, customHostCacheMax)
	}
}
