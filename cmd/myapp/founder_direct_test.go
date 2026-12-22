package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

// #1184: public pages may offer verification, but nobody gets a phone
// number from visiting a page or posting a form without a challenge.
func TestFounderDirectPublicRoutes(t *testing.T) {
	const (
		base   = "https://aumkeeper.test"
		number = "+12025550147"
		secret = "synthetic-turnstile-secret"
		site   = "synthetic-turnstile-site"
	)
	t.Setenv("BASE_URL", base)
	config := map[string]string{
		"FOUNDER_DIRECT_ENABLED":   "true",
		"FOUNDER_DIRECT_AVAILABLE": "true",
		"FOUNDER_DIRECT_NUMBER":    number,
		"TURNSTILE_SITE_KEY":       site,
		"TURNSTILE_SECRET_KEY":     secret,
	}
	for _, tc := range []struct {
		name          string
		configured    bool
		missingSecret bool
	}{
		{name: "unset"},
		{name: "missing secret", missingSecret: true},
		{name: "configured", configured: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range config {
				if !tc.configured && (!tc.missingSecret || k == "TURNSTILE_SECRET_KEY") {
					v = ""
				}
				t.Setenv(k, v)
			}
			app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), nil), true)
			request := func(path, origin string) *httptest.ResponseRecorder {
				t.Helper()
				req := httptest.NewRequest(http.MethodGet, base+path, nil)
				if origin != "" {
					req = httptest.NewRequest(http.MethodPost, base+path, strings.NewReader("cf-turnstile-response="))
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					req.Header.Set("Origin", origin)
				}
				rec := httptest.NewRecorder()
				app.ServeHTTP(rec, req)
				check := func(s string) {
					t.Helper()
					if strings.Contains(s, secret) || strings.Contains(s, number[1:]) || strings.Contains(s, "tel:") || strings.Contains(s, "sms:") {
						t.Errorf("%s %s leaked contact details or a secret before verification", req.Method, path)
					}
				}
				check(rec.Body.String())
				for _, values := range rec.Header() {
					for _, value := range values {
						check(value)
					}
				}
				return rec
			}
			for _, path := range []string{"/help", "/connect"} {
				rec := request(path, "")
				linked := strings.Contains(rec.Body.String(), `href="/founder-direct"`)
				if rec.Code != http.StatusOK || linked != tc.configured {
					t.Errorf("GET %s: status %d, link present %t, want 200 and link present %t", path, rec.Code, linked, tc.configured)
				}
			}
			const path = "/founder-direct"
			page := request(path, "")
			if !tc.configured {
				if page.Code != http.StatusNotFound {
					t.Errorf("disabled GET: got %d, want 404", page.Code)
				}
				return
			}
			if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), site) {
				t.Errorf("GET challenge: status %d, want 200 and public site key", page.Code)
			}
			if rec := request(path, "https://other.test"); rec.Code != http.StatusForbidden {
				t.Errorf("cross-origin POST: got %d, want 403", rec.Code)
			}
			switch rec := request(path, base); rec.Code {
			case http.StatusBadRequest, http.StatusForbidden, http.StatusUnprocessableEntity:
			case http.StatusOK:
				if !strings.Contains(rec.Body.String(), site) {
					t.Error("missing token did not return a fresh challenge")
				}
			default:
				t.Errorf("missing token: unexpected status %d", rec.Code)
			}
		})
	}
}
