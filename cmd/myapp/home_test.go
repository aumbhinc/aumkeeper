package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/render"
)

// An unknown address must not answer with the home page: search engines and
// ad reviewers would treat it, and a missing /privacy, as a real page.
func TestUnknownPathsAreNotFound(t *testing.T) {
	h := handlers.NewHomeHandler(render.NewRenderer(loadTemplates(t), false))
	for path, want := range map[string]int{
		"/":             http.StatusOK,
		"/?msg=x":       http.StatusOK,
		"/privacy":      http.StatusNotFound,
		"/no/such/page": http.StatusNotFound,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("%s: status %d, want %d", path, rec.Code, want)
		}
	}
}
