package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"aumkeeper/internal/render"
)

// The server wraps every route with security headers and cross-site
// request blocking; the Stripe webhook stays reachable from Stripe.
func TestSecureHandlerWrapsRoutes(t *testing.T) {
	mux := buildRoutes(render.NewRenderer(loadTemplates(t), false), nil, nil)
	h := secureHandler(mux, false)

	req := httptest.NewRequest(http.MethodGet, "https://app.test/healthz", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz: %d", rec.Code)
	}
	for _, k := range []string{"Content-Security-Policy", "X-Frame-Options", "Strict-Transport-Security"} {
		if rec.Header().Get(k) == "" {
			t.Errorf("missing %s", k)
		}
	}

	post := func(path string) int {
		req := httptest.NewRequest(http.MethodPost, "https://app.test"+path, nil)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Origin", "https://evil.test")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, p := range []string{"/addcustomer", "/online-store", "/feedback", "/auth/signin"} {
		if code := post(p); code != http.StatusForbidden {
			t.Errorf("cross-site POST %s: %d, want 403", p, code)
		}
	}
	if code := post("/stripe/webhook"); code == http.StatusForbidden {
		t.Errorf("Stripe webhook blocked by the cross-site check")
	}

	// No HSTS in development, where the app runs on plain localhost.
	rec = httptest.NewRecorder()
	secureHandler(mux, true).ServeHTTP(rec, req)
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("HSTS in development: %q", got)
	}
}
