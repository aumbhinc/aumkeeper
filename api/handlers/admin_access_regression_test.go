package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPlatformAdminAnonymousAccessDenied(t *testing.T) {
	admin := NewAdminHandler(nil, nil, nil, nil)
	feedback := NewFeedbackHandler(nil, nil)
	for _, tc := range []struct {
		name    string
		method  string
		path    string
		handler http.Handler
	}{
		{"overview", http.MethodGet, "/admin", admin},
		{"business export", http.MethodGet, "/admin/businesses.csv", admin},
		{"feedback inbox", http.MethodGet, "/admin/feedback", feedback},
		{"feedback mutation", http.MethodPost, "/admin/feedback/1", feedback},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			tc.handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404", w.Code)
			}
		})
	}
}
