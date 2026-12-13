package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/render"
)

func TestAudienceDirectory(t *testing.T) {
	app := buildRoutes(render.NewRenderer(loadTemplates(t), false), nil)
	get := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", path, rec.Code)
		}
		return rec.Body.String()
	}

	home := get("/")
	directory := get("/for")
	for _, path := range []string{"/", "/for", "/features/orders"} {
		body := get(path)
		header, _, hasHeader := strings.Cut(body, "</header>")
		_, afterFooter, hasFooter := strings.Cut(body, `<footer class="site-footer">`)
		footer, _, footerClosed := strings.Cut(afterFooter, "</footer>")
		if !hasHeader || strings.Contains(header, `href="/for"`) {
			t.Errorf("%s: public header should omit the audience directory", path)
		}
		link := `<a href="/for">Who it’s for</a>`
		if path == "/for" {
			link = `<a href="/for" aria-current="page">Who it’s for</a>`
		}
		if !hasFooter || !footerClosed || !strings.Contains(footer, link) {
			t.Errorf("%s: missing audience directory link in the footer", path)
		}
	}
	for _, section := range []string{"business-types", "founders", "team-roles", "educators"} {
		if !strings.Contains(home, `href="/for#`+section+`"`) || !strings.Contains(directory, `id="`+section+`"`) {
			t.Errorf("missing homepage path to %s", section)
		}
	}

	for _, path := range []string{"/tools/business-plan-generator", "/tools/profit-margin-calculator", "/features/orders", "/features/products", "/features/staff", "/features/customers", "/help"} {
		if !strings.Contains(directory, `href="`+path+`"`) {
			t.Errorf("missing directory link to %s", path)
		}
		get(path)
	}

	sitemap := get("/sitemap.xml")
	if !strings.Contains(sitemap, "<loc>https://aumkeeper.com/for</loc>") {
		t.Error("directory missing from sitemap")
	}
	for _, slug := range handlers.IndustrySlugs {
		path := "/for/" + slug
		if !strings.Contains(directory, `href="`+path+`"`) || !strings.Contains(sitemap, "<loc>https://aumkeeper.com"+path+"</loc>") {
			t.Errorf("%s missing from directory or sitemap", path)
		}
		get(path)
	}
}
