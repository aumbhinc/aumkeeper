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

func TestCatalogIssuesPickup(t *testing.T) {
	base := catalogCheck{ID: 7, PriceCents: 500, Stock: 3, HasPhoto: true}
	offered := base
	offered.Published, offered.Pickup = true, true
	if got := catalogIssues(offered); len(got) != 0 {
		t.Fatalf("a published product offered for pickup has issues: %+v", got)
	}
	hidden := base
	hidden.Published = true
	got := catalogIssues(hidden)
	if len(got) != 1 || !got[0].Blocking || got[0].Link != "#product-7" {
		t.Fatalf("a published product without pickup must be blocked and link to its form: %+v", got)
	}
	// Not yet online: publishing turns pickup on, so there is nothing to flag.
	if got := catalogIssues(base); len(got) != 0 {
		t.Fatalf("an unpublished product is not flagged for pickup: %+v", got)
	}
}

func TestStoreIssues(t *testing.T) {
	full := storeCheck{Exists: true, Address: "1 Main St", Phone: "555 0100", Email: "a@example.test"}
	if got := storeIssues(full); len(got) != 0 {
		t.Fatalf("a complete store has issues: %+v", got)
	}
	if got := storeIssues(storeCheck{Exists: true, Address: "1 Main St", Email: "a@example.test"}); len(got) != 0 {
		t.Fatalf("one contact method is enough: %+v", got)
	}
	if got := storeIssues(storeCheck{}); len(got) != 1 || !got[0].Blocking || got[0].Link != "/online-store" {
		t.Fatalf("no store must be one blocking issue: %+v", got)
	}
	got := storeIssues(storeCheck{Exists: true, PickupPaused: true, Address: "  "})
	if len(got) != 3 || !got[0].Blocking || !got[1].Blocking || got[2].Blocking {
		t.Fatalf("paused, no address (blocking), no contact (warning), in that order: %+v", got)
	}
	legacy := storeIssues(storeCheck{Exists: true, LegacyPickup: true, Phone: "555 0100"})
	if len(legacy) != 1 || legacy[0].Blocking {
		t.Fatalf("a live store from before addresses were required only warns: %+v", legacy)
	}
	for _, i := range got {
		if i.Link == "" || i.LinkText == "" {
			t.Errorf("every issue must link to where it is fixed: %+v", i)
		}
	}
}
