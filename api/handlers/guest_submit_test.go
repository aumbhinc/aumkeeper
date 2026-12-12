package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGuestSubmitDisabled(t *testing.T) {
	w := httptest.NewRecorder()
	NewGuestSubmitHandler(nil, nil, false, nil, "").ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/shop/test/cart/checkout", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", w.Code)
	}
}
