package main

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/api"
	"aumkeeper/api/handlers"
	"aumkeeper/internal/render"
)

func loadTemplates(t *testing.T) *template.Template {
	t.Helper()
	tmpl := template.New("").Funcs(api.FuncMap())
	for _, g := range []string{"../../api/templates/*.html", "../../api/templates/partials/*.html"} {
		if _, err := tmpl.ParseGlob(g); err != nil {
			t.Fatalf("parse %s: %v", g, err)
		}
	}
	return tmpl
}

// Every page must render without a database (local / mock mode).
func TestPagesRenderWithoutDB(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	pages := map[string]http.Handler{
		"/":          handlers.NewHomeHandler(r),
		"/dashboard": handlers.NewDashboardHandler(r),
		"/staffs":    handlers.NewStaffsHandler(r, nil),
	}
	for path, h := range pages {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status %d: %s", path, rec.Code, rec.Body.String())
		}
	}

	rec := httptest.NewRecorder()
	handlers.NewStaffsHandler(r, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/staffs", nil))
	if !strings.Contains(rec.Body.String(), "Staff list is unavailable") {
		t.Error("staffs page should explain the list is unavailable without a DB")
	}
	if strings.Contains(rec.Body.String(), "John Doe") {
		t.Error("staffs page still contains hardcoded sample staff")
	}
}
