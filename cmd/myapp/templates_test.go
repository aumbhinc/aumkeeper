package main

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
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
		"/":           handlers.NewHomeHandler(r),
		"/dashboard":  handlers.NewDashboardHandler(r),
		"/staffs":     handlers.NewStaffsHandler(r, nil),
		"/timeclock":  handlers.NewTimeClockHandler(r, nil),
		"/timesheet":  handlers.NewTimesheetHandler(r, nil, nil),
		"/products":   handlers.NewProductsHandler(r, nil),
		"/addproduct": handlers.NewAddProductHandler(r, nil),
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

func TestTimeclockPageWithoutDB(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	h := handlers.NewTimeClockHandler(r, nil)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/timeclock", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "Timeclock is unavailable") {
		t.Error("timeclock page should explain it is unavailable without a DB")
	}
	if strings.Contains(body, "John Doe") || strings.Contains(body, "Rachel Ying") {
		t.Error("timeclock page still contains hardcoded sample staff")
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/timeclock", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("POST without DB: want 503, got %d", rec.Code)
	}
}

func TestProductsPageWithoutDB(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	rec := httptest.NewRecorder()
	handlers.NewProductsHandler(r, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/products", nil))
	if !strings.Contains(rec.Body.String(), "Product list is unavailable") {
		t.Error("products page should explain the list is unavailable without a DB")
	}
}

// Bad numbers must come back as field errors (422) with the user's input
// kept, never be saved as 0. These fail before the service is called.
func TestAddProductRejectsBadNumbers(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	form := url.Values{"name": {"Rice"}, "price": {"12,99"}, "stockQuantity": {"1.5"}}
	req := httptest.NewRequest(http.MethodPost, "/addproduct", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handlers.NewAddProductHandler(r, nil).ServeHTTP(rec, req)

	body := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422", rec.Code)
	}
	for _, want := range []string{"Enter an amount such as 12.50", "Enter a whole number", `value="12,99"`, `value="Rice"`} {
		if !strings.Contains(body, want) {
			t.Errorf("response missing %q", want)
		}
	}
}
