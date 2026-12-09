package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/render"
)

// The server refuses oversized form posts before any handler reads them,
// and every response carries a request ID.
func TestServerLimitsAndRequestID(t *testing.T) {
	h := httpsec.RequestID(httpsec.AccessLog(secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), nil, nil), true)))

	req := httptest.NewRequest(http.MethodPost, "/addcustomer", bytes.NewReader(make([]byte, httpsec.MaxFormBody+1)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized form: %d, want 413", rec.Code)
	}
	if rec.Header().Get("X-Request-Id") == "" {
		t.Error("responses carry X-Request-Id")
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Request-Id") == "" {
		t.Errorf("healthz: %d", rec.Code)
	}
}
