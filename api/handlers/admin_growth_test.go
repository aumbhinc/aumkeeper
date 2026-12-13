package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
