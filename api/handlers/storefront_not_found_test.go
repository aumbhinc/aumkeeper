package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A missing or unpublished store gets the branded page, still with 404, and
// the page names no store (#1198).
func TestStorefrontNotFoundBrandedAndNeutral(t *testing.T) {
	old := StoreAppOrigin
	StoreAppOrigin = "https://aumkeeper.com/"
	t.Cleanup(func() { StoreAppOrigin = old })

	rec := httptest.NewRecorder()
	StorefrontNotFound(rec, httptest.NewRequest(http.MethodGet, "/shop/kramerglass", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("content type %q", ct)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Robots-Tag") != "noindex" {
		t.Fatalf("headers %v", rec.Header())
	}
	body := rec.Body.String()
	for _, want := range []string{"We couldn&#39;t find this store", `name="viewport"`, `href="https://aumkeeper.com/"`, `href="https://aumkeeper.com/online-store"`, "Put my store live"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "404 page not found") || strings.Contains(strings.ToLower(body), "kramerglass") {
		t.Errorf("page shows the raw error or the requested store name")
	}

	head := httptest.NewRecorder()
	StorefrontNotFound(head, httptest.NewRequest(http.MethodHead, "/shop/x", nil))
	if head.Code != http.StatusNotFound || head.Body.Len() != 0 {
		t.Fatalf("HEAD: %d with %d body bytes", head.Code, head.Body.Len())
	}
}

// With no origin configured the links stay relative to the app's host.
func TestStorefrontNotFoundRelativeLinks(t *testing.T) {
	old := StoreAppOrigin
	StoreAppOrigin = ""
	t.Cleanup(func() { StoreAppOrigin = old })
	rec := httptest.NewRecorder()
	StorefrontNotFound(rec, httptest.NewRequest(http.MethodGet, "/shop/none", nil))
	if !strings.Contains(rec.Body.String(), `href="/online-store"`) {
		t.Fatal("owner link not relative")
	}
}
