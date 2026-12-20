package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/success"
)

func TestSuccessRequiresAdmin(t *testing.T) {
	h := &AdminHandler{Success: func(context.Context) ([]success.Customer, bool, error) {
		t.Fatal("unauthorized request loaded customer success")
		return nil, false, nil
	}}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/success", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("got %d", w.Code)
	}
}

func TestSuccessPage(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) *time.Time { x := now.Add(-d); return &x }
	stuck := success.Classify(success.Signals{WorkspaceID: 1, Name: "Glass <Shop>", CreatedAt: now.Add(-10 * 24 * time.Hour),
		FirstProductAt: ago(5 * 24 * time.Hour)}, now)
	waiting := success.Classify(success.Signals{WorkspaceID: 2, Name: "Corner", CreatedAt: now.Add(-time.Hour),
		StoreEnabled: true, PublishedCount: 1, OrderableCount: 1, FirstOnlineAt: ago(30 * time.Hour), OrdersWaiting: 1}, now)
	moving := success.Classify(success.Signals{WorkspaceID: 3, Name: "New Cafe", CreatedAt: now.Add(-10 * time.Minute)}, now)
	list := []success.Customer{moving, stuck, waiting}
	success.Sort(list)

	h := &AdminHandler{Success: func(context.Context) ([]success.Customer, bool, error) { return list, false, nil }}
	w := httptest.NewRecorder()
	h.success(w, httptest.NewRequest(http.MethodGet, "/admin/success", nil))
	body := w.Body.String()
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(body, `name="viewport"`) {
		t.Fatalf("unexpected response %d", w.Code)
	}
	for _, want := range []string{
		"<strong>2 need a person</strong>",
		"Glass &lt;Shop&gt;",
		"No progress for 5 days",
		"In the way: 1 online order waiting over 24 hours",
		"Next: Add the first product with a price",
		"No stalled businesses.",
		"<li>Registered <strong>1</strong></li>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Count(body, `href="mailto:`) != 0 {
		t.Error("no owner email, so no draft link")
	}
	if strings.Contains(body, "Glass <Shop>") {
		t.Error("business name not escaped")
	}
	person, movingAt := strings.Index(body, "<h2>Needs a person</h2>"), strings.Index(body, "<h2>Moving</h2>")
	if i := strings.Index(body, "New Cafe"); person < 0 || movingAt < person || i < movingAt {
		t.Error("a moving business must be listed after the ones needing a person")
	}

	h.Success = func(context.Context) ([]success.Customer, bool, error) { return nil, false, errors.New("down") }
	w = httptest.NewRecorder()
	h.success(w, httptest.NewRequest(http.MethodGet, "/admin/success", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("load error: got %d", w.Code)
	}
	h.Success = nil
	w = httptest.NewRecorder()
	h.success(w, httptest.NewRequest(http.MethodGet, "/admin/success", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired: got %d", w.Code)
	}
}

func TestSuccessCardDraftsAnEmailOnlyWhenStuck(t *testing.T) {
	now := time.Now()
	stuck := success.Classify(success.Signals{WorkspaceID: 1, Name: "Glass", OwnerEmail: "owner@example.test",
		CreatedAt: now.Add(-10 * 24 * time.Hour)}, now)
	card := successCard(stuck, now, time.UTC)
	if !strings.Contains(card, `href="mailto:owner@example.test?subject=Your%20AumKeeper%20store`) || !strings.Contains(card, "no%20products%20yet") {
		t.Fatalf("stuck card: %s", card)
	}
	fresh := success.Classify(success.Signals{WorkspaceID: 2, Name: "New", OwnerEmail: "new@example.test", CreatedAt: now}, now)
	if strings.Contains(successCard(fresh, now, time.UTC), "mailto:") {
		t.Fatal("a business that is moving gets no draft")
	}
}
