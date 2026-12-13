package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPublishingRequiresManager(t *testing.T) {
	h := NewPublishingHandler(nil)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, "/online-store/products", nil))
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s: got %d, want 403", method, w.Code)
		}
	}
}

func TestCatalogIssues(t *testing.T) {
	ok := catalogCheck{ID: 7, PriceCents: 500, Stock: 3, HasPhoto: true}
	if got := catalogIssues(ok); len(got) != 0 {
		t.Fatalf("a complete product has issues: %+v", got)
	}
	got := catalogIssues(catalogCheck{ID: 7, PriceCents: 0, Stock: 0, SameName: 2})
	if len(got) != 4 {
		t.Fatalf("want 4 issues, got %+v", got)
	}
	if !got[0].Blocking || got[1].Blocking || got[2].Blocking || got[3].Blocking {
		t.Errorf("blocking issues must come first: %+v", got)
	}
	if got[0].Link != "#price-7" || got[1].Link != "/products/7" {
		t.Errorf("issues must link to the field to fix: %+v", got[:2])
	}
}
