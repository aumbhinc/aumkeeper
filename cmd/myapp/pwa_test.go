package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

// The manifest and service worker are served from the site root with the
// right types, every icon they name exists, and pages link them.
func TestInstallableApp(t *testing.T) {
	mux := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), nil, nil), true)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	rec := get("/manifest.webmanifest")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/manifest+json" {
		t.Fatalf("manifest: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var m struct {
		Name, StartURL, Display, Scope string
		Icons                          []struct{ Src, Sizes, Purpose string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("manifest JSON: %v", err)
	}
	if m.Name != "AumKeeper" || m.Display != "standalone" || m.Scope != "/" {
		t.Errorf("manifest %+v", m)
	}
	sizes := map[string]bool{}
	for _, ic := range m.Icons {
		sizes[ic.Sizes+" "+ic.Purpose] = true
		if _, err := os.Stat(staticFile(ic.Src)); err != nil {
			t.Errorf("icon %s: %v", ic.Src, err)
		}
	}
	for _, want := range []string{"192x192 any", "512x512 any", "512x512 maskable"} {
		if !sizes[want] {
			t.Errorf("manifest needs a %s icon", want)
		}
	}
	if _, err := os.Stat(staticFile("/static/icons/apple-touch-icon.png")); err != nil {
		t.Errorf("apple-touch-icon: %v", err)
	}

	sw := get("/sw.js")
	if sw.Code != http.StatusOK || !strings.HasPrefix(sw.Header().Get("Content-Type"), "text/javascript") ||
		sw.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(sw.Body.String(), `addEventListener("fetch"`) {
		t.Fatalf("service worker: %d %q", sw.Code, sw.Header().Get("Content-Type"))
	}
	if strings.Contains(sw.Body.String(), "caches.") {
		t.Error("the service worker must not cache private pages")
	}

	for _, page := range []string{"/", "/help", "/features/orders"} {
		body := get(page).Body.String()
		if !strings.Contains(body, `rel="manifest" href="/manifest.webmanifest"`) || !strings.Contains(body, "apple-touch-icon") {
			t.Errorf("%s doesn't link the manifest and home-screen icon", page)
		}
	}
}

// staticFile is where /static/... is on disk, seen from this package's
// directory (the server serves api/static from the repository root).
func staticFile(urlPath string) string {
	return filepath.Join("..", "..", "api", "static", strings.TrimPrefix(urlPath, "/static/"))
}
