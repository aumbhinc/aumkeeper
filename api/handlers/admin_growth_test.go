package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/growth"
	"aumkeeper/internal/repository"
)

func TestGrowthRequiresAdmin(t *testing.T) {
	h := &AdminHandler{Growth: func(context.Context) ([3]int64, error) {
		t.Fatal("unauthorized request queried growth metrics")
		return [3]int64{}, nil
	}}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/growth", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("got %d", w.Code)
	}
}

func TestGrowthRequiresAdminForFunnel(t *testing.T) {
	h := &AdminHandler{Funnel: func(context.Context) (growth.Funnel, error) {
		t.Fatal("unauthorized request queried the funnel")
		return growth.Funnel{}, nil
	}}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/growth", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("got %d", w.Code)
	}
}

func TestGrowthFunnelView(t *testing.T) {
	h := &AdminHandler{
		Growth: func(context.Context) ([3]int64, error) { return [3]int64{10, 5, 2}, nil },
		Funnel: func(context.Context) (growth.Funnel, error) {
			return growth.Funnel{Visits: 200, Signups: 20, Businesses: 10, FirstSales: 5, Paying: 2}, nil
		},
	}
	w := httptest.NewRecorder()
	h.growth(w, httptest.NewRequest(http.MethodGet, "/admin/growth", nil))
	body := w.Body.String()
	for _, want := range []string{
		"<h2>Funnel</h2>",
		"<tr><td>Visits</td><td>200</td><td>—</td></tr>",
		"<tr><td>Sign-ups</td><td>20</td><td>10%</td></tr>",
		"<tr><td>Businesses set up</td><td>10</td><td>50%</td></tr>",
		"<tr><td>First paid sale</td><td>5</td><td>50%</td></tr>",
		"<tr><td>Paying businesses</td><td>2</td><td>40%</td></tr>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("growth page missing %q", want)
		}
	}
	h.Funnel = func(context.Context) (growth.Funnel, error) { return growth.Funnel{}, errors.New("down") }
	w = httptest.NewRecorder()
	h.growth(w, httptest.NewRequest(http.MethodGet, "/admin/growth", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "The funnel can't be loaded right now.") {
		t.Fatalf("a funnel error must leave the page working: %d", w.Code)
	}
}

func TestGrowthView(t *testing.T) {
	h := &AdminHandler{Growth: func(context.Context) ([3]int64, error) {
		return [3]int64{7, 3, 1}, nil
	}}
	w := httptest.NewRecorder()
	h.growth(w, httptest.NewRequest(http.MethodGet, "/admin/growth", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<dd>7</dd>") ||
		!strings.Contains(w.Body.String(), `name="viewport"`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unexpected growth response")
	}
	h.Growth = nil
	w = httptest.NewRecorder()
	h.growth(w, httptest.NewRequest(http.MethodGet, "/admin/growth", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d", w.Code)
	}
}

// Every publishing page records going online now; only the Go online tap is
// timed, and the caption says so (#1671).
func TestGoOnlineCaptionMatchesWhatIsCounted(t *testing.T) {
	body := goOnlineTable(repository.OnboardingFunnel{})
	if !strings.Contains(body, "Went online counts every way of publishing (only the Go online tap for businesses set up before Dec 29, 2026); times run from the sign-in link to the Go online tap.") {
		t.Errorf("caption: %s", body)
	}
}
