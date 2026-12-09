package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"aumkeeper/internal/render"
)

// Without a database the app is alive (/healthz) but not ready (/readyz),
// so an uptime monitor on /readyz reports a database outage.
func TestReadyzWithoutDatabase(t *testing.T) {
	mux := buildRoutes(render.NewRenderer(loadTemplates(t), false), nil, nil)
	for path, want := range map[string]int{"/healthz": http.StatusOK, "/readyz": http.StatusServiceUnavailable} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
}
