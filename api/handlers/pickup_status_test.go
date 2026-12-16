package handlers

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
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
		}, "secret-token", time.UTC, placed.Add(2*time.Hour))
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

// A store estimate that has passed on an order that is still not ready
// shows as running late, and says so plainly (#526 "delayed").
func TestPickupStatusDelayedAndEstimate(t *testing.T) {
	store := repository.Storefront{
		Slug: "corner", DisplayName: "Corner Shop", ContactEmail: "hi@corner.test",
		PickupAddress: "12 Main St", PublicPhone: "555-0100", ArrivalInstructions: "Use the side door.",
	}
	placed := time.Date(2026, 12, 12, 18, 30, 0, 0, time.UTC)
	estimate := placed.Add(30 * time.Minute)
	view := func(stage string, now time.Time) pickupStatusView {
		return pickupStatusFor(store, repository.PickupStatus{
			Number: 42, Stage: stage, PlacedAt: placed, UpdatedAt: placed, DueCents: 500, TotalCents: 500,
			EstimateAt: &estimate,
		}, "secret-token", time.UTC, now)
	}
	if v := view("accepted", placed.Add(10*time.Minute)); v.Delayed || v.Title != "Accepted" || !strings.Contains(v.Message, "about 7:00 PM") {
		t.Errorf("before the estimate: %+v", v)
	}
	if v := view("accepted", placed.Add(24*time.Hour)); !strings.Contains(v.Message, "Sat, Dec 12 at 7:00 PM") {
		t.Errorf("an estimate on another day should name the day: %q", v.Message)
	}
	for _, stage := range []string{"accepted", "preparing"} {
		v := view(stage, estimate.Add(time.Minute))
		if !v.Delayed || v.Title != "Running late" || v.Refresh == 0 || v.Terminal {
			t.Errorf("%s past the estimate: %+v", stage, v)
		}
		if !strings.Contains(v.Next, "You pay when you pick up") {
			t.Errorf("%s: next step lost the payment note: %q", stage, v.Next)
		}
	}
	for _, stage := range []string{"ready", "collected", "cancelled", "new"} {
		if v := view(stage, estimate.Add(time.Hour)); v.Delayed {
			t.Errorf("%s is never shown as delayed", stage)
		}
	}
	v := view("preparing", estimate.Add(time.Minute))
	var buf bytes.Buffer
	if err := commercePages.ExecuteTemplate(&buf, "order_status.html", v); err != nil {
		t.Fatal(err)
	}
	page := buf.String()
	for _, want := range []string{"Running late", "12 Main St", "Use the side door.", "555-0100", "hi@corner.test"} {
		if !strings.Contains(page, want) {
			t.Errorf("page is missing %q", want)
		}
	}
}

// Only an owner or admin can stop a customer's order link; the repository is
// never reached for anyone else.
func TestPickupQueueRevokeLinkNeedsOwnerOrAdmin(t *testing.T) {
	h := NewPickupQueueHandler(nil, nil, nil, time.UTC)
	for _, acct := range []domain.Account{
		{Role: domain.RoleMember, Workspace: &domain.Workspace{}},
		{},
	} {
		body := strings.NewReader("action=revoke_link")
		r := httptest.NewRequest(http.MethodPost, "/orders/pickups/7", body)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r = r.WithContext(context.WithValue(r.Context(), accountKey{}, acct))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusForbidden {
			t.Errorf("role %q: status = %d, want 403", acct.Role, rec.Code)
		}
	}
}
