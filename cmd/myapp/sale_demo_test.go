package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

func TestPublicSaleDemo(t *testing.T) {
	app := buildRoutes(render.NewRenderer(loadTemplates(t), false), nil)
	for _, tc := range []struct {
		method, path string
		status       int
		markers      []string
	}{
		{http.MethodGet, "/", http.StatusOK, []string{`href="/demo"`}},
		{http.MethodGet, "/demo", http.StatusOK, []string{
			"Try a sale at Corner Market", `id="sample-sale-form"`, `data-stock="12"`,
			`href="/#start"`, `src="/static/sale-demo.js`,
		}},
		{http.MethodPost, "/demo", http.StatusNotFound, nil},
		{http.MethodGet, "/sitemap.xml", http.StatusOK, []string{"<loc>https://aumkeeper.com/demo</loc>"}},
	} {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.status {
			t.Errorf("%s %s: got %d, want %d", tc.method, tc.path, rec.Code, tc.status)
		}
		for _, marker := range tc.markers {
			if !strings.Contains(rec.Body.String(), marker) {
				t.Errorf("%s missing %q", tc.path, marker)
			}
		}
	}
}
