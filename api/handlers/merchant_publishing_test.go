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
