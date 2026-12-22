package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/repository"
)

// noStoreDB finds no store. Any other database call panics.
type noStoreDB struct{ repository.CommerceDB }

func (noStoreDB) QueryRow(context.Context, string, ...any) pgx.Row { return noStoreRow{} }

type noStoreRow struct{}

func (noStoreRow) Scan(...any) error { return pgx.ErrNoRows }

// Every page a customer can open from a shared link answers a missing or
// unpublished store the same way: the store, a product and a quote request.
func TestSharedLinksOfAMissingStoreAreBranded(t *testing.T) {
	db := noStoreDB{}
	for target, h := range map[string]http.Handler{
		"/shop/example-bakery":               NewPublicStorefrontHandler(db, true),
		"/shop/example-bakery/p/7":           NewPublicProductHandler(db, true),
		"/shop/example-bakery/ask?product=7": NewServiceInquiryHandler(db, make([]byte, 32), true),
	} {
		mux := http.NewServeMux()
		mux.Handle("GET /shop/{slug}", h)
		mux.Handle("GET /shop/{slug}/p/{id}", h)
		mux.Handle("GET /shop/{slug}/ask", h)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "find this store") {
			t.Errorf("%s: status %d, body %.120q", target, rec.Code, rec.Body.String())
		}
	}
}

// A missing or unpublished store gets the branded page, still with 404, and
// the page names no store (#1198).
func TestStorefrontNotFoundBrandedAndNeutral(t *testing.T) {
	SetStoreAppOrigin("https://aumkeeper.com/")
	t.Cleanup(func() { SetStoreAppOrigin("") })

	rec := httptest.NewRecorder()
	StorefrontNotFound(rec, httptest.NewRequest(http.MethodGet, "/shop/example-bakery", nil))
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
	for _, want := range []string{"find this store", `name="viewport"`, `href="https://aumkeeper.com/"`, `href="https://aumkeeper.com/online-store"`, "One tap puts your store online"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "404 page not found") || strings.Contains(strings.ToLower(body), "example-bakery") {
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
	SetStoreAppOrigin("")
	rec := httptest.NewRecorder()
	StorefrontNotFound(rec, httptest.NewRequest(http.MethodGet, "/shop/none", nil))
	if !strings.Contains(rec.Body.String(), `href="/online-store"`) {
		t.Fatal("owner link not relative")
	}
}
