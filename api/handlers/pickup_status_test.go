package handlers

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/repository"
)

func TestPickupStatusPathKeepsSecretInQuery(t *testing.T) {
	got := PickupStatusPath("corner-shop", "ab-_cd")
	if got != "/shop/corner-shop/order?t=ab-_cd" {
		t.Fatalf("path = %q", got)
	}
}

// Every stage renders, tells the guest what to do next, and only open
// orders reload themselves.
func TestPickupStatusPage(t *testing.T) {
	store := repository.Storefront{Slug: "corner", DisplayName: "Corner Shop", ContactEmail: "hi@corner.test"}
	placed := time.Date(2026, 12, 12, 18, 30, 0, 0, time.UTC)
	for stage, want := range map[string]struct {
		title   string
		refresh bool
		due     bool
	}{
		"new":       {"Received", true, true},
		"accepted":  {"Accepted", true, true},
		"preparing": {"Being prepared", true, true},
		"ready":     {"Ready for pickup", true, true},
		"collected": {"Picked up", false, true},
		"cancelled": {"Cancelled", false, false},
	} {
		v := pickupStatusFor(store, repository.PickupStatus{
			Number: 42, Stage: stage, PlacedAt: placed, UpdatedAt: placed.Add(time.Hour),
			DueCents: 1250, TotalCents: 1250,
			Lines: []repository.PickupStatusLine{{Name: "Coffee", Quantity: 1, TotalCents: 1250}},
		}, "secret-token", time.UTC)
		var buf bytes.Buffer
		if err := commercePages.ExecuteTemplate(&buf, "order_status.html", v); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		page := buf.String()
		if !strings.Contains(page, want.title) || !strings.Contains(page, "ORD-0042") || !strings.Contains(page, "Coffee") {
			t.Errorf("%s: page is missing its title, order code or items", stage)
		}
		if got := strings.Contains(page, `http-equiv="refresh"`); got != want.refresh {
			t.Errorf("%s: auto refresh = %t, want %t", stage, got, want.refresh)
		}
		if got := strings.Contains(page, "Amount due at pickup"); got != want.due {
			t.Errorf("%s: amount due shown = %t, want %t", stage, got, want.due)
		}
		if !strings.Contains(page, `role="status"`) {
			t.Errorf("%s: status is not announced", stage)
		}
		// Without script the page reloads itself; with script it checks in
		// place and can say when a check failed (#526). A finished order
		// does neither.
		if got := strings.Contains(page, `<noscript><meta http-equiv="refresh" content="60"></noscript>`); got != want.refresh {
			t.Errorf("%s: no-script reload = %t, want %t", stage, got, want.refresh)
		}
		if strings.Contains(strings.ReplaceAll(page, "<noscript><meta", ""), "<meta http-equiv") {
			t.Errorf("%s: the page reloads itself even with script, which loses the order when the connection fails", stage)
		}
		if got := strings.Contains(page, `data-refresh="60"`) && strings.Contains(page, "fetch(location.href"); got != want.refresh {
			t.Errorf("%s: in-place checking = %t, want %t", stage, got, want.refresh)
		}
		if !strings.Contains(page, `id="order-stale" role="status" hidden`) || !strings.Contains(page, `data-title="`+want.title+`"`) {
			t.Errorf("%s: page lacks the hidden out-of-date notice or its status name", stage)
		}
		if strings.Contains(page, "<h1 role=") {
			t.Errorf("%s: the heading must stay a heading for screen readers", stage)
		}
	}
}

func TestPickupRecoverPage(t *testing.T) {
	store := repository.Storefront{Slug: "corner", DisplayName: "Corner Shop"}
	for _, v := range []pickupRecoverView{{Store: store}, {Store: store, Invalid: true}, {Store: store, Sent: true}} {
		var buf bytes.Buffer
		if err := commercePages.ExecuteTemplate(&buf, "order_recover.html", v); err != nil {
			t.Fatal(err)
		}
		page := buf.String()
		if !strings.Contains(page, `action="/shop/corner/order/recover"`) {
			t.Error("recovery form posts to the wrong place")
		}
		if got := strings.Contains(page, "isn't working"); got != v.Invalid {
			t.Errorf("invalid-link notice = %t, want %t", got, v.Invalid)
		}
	}
}

func TestPickupStatusHandlersWithoutDatabase(t *testing.T) {
	w := httptest.NewRecorder()
	NewPickupStatusHandler(nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/shop/x/order?t=abc", nil))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Referrer-Policy") != "no-referrer" || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Errorf("status page: %d %q %q", w.Code, w.Header().Get("Referrer-Policy"), w.Header().Get("Cache-Control"))
	}
	w = httptest.NewRecorder()
	NewPickupRecoverHandler(nil, nil, "", nil).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/shop/x/order/recover", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("recover: got %d, want 503", w.Code)
	}
}
