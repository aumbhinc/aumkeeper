package handlers

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/api"
	"aumkeeper/internal/render"
)

func featureTestServer(t *testing.T) *http.ServeMux {
	t.Helper()
	tpl := template.New("").Funcs(api.FuncMap())
	template.Must(tpl.ParseGlob("../templates/*.html"))
	template.Must(tpl.ParseGlob("../templates/partials/*.html"))
	mux := http.NewServeMux()
	mux.Handle("GET /features/{module}", NewFeaturesHandler(render.NewRenderer(tpl, false)))
	return mux
}

func TestFeaturePages(t *testing.T) {
	mux := featureTestServer(t)
	for _, slug := range FeatureSlugs {
		page, ok := FeaturePage(slug)
		if !ok {
			t.Fatalf("no content for %q", slug)
		}
		if len(page.Problems) == 0 || len(page.Benefits) == 0 || len(page.Details) == 0 || len(page.FAQ) == 0 {
			t.Errorf("%s: a section is empty", slug)
		}
		if len(page.Others) != len(FeatureSlugs)-1 {
			t.Errorf("%s: %d links to other pages, want %d", slug, len(page.Others), len(FeatureSlugs)-1)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/features/"+slug, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", slug, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{
			template.HTMLEscapeString(page.Headline),
			`action="/auth/start"`,
			`href="/features/` + slug + `" aria-current="page"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: page is missing %q", slug, want)
			}
		}
		for _, o := range page.Others {
			if !strings.Contains(body, `class="other reveal" href="/features/`+o.Slug+`"`) {
				t.Errorf("%s: no card linking to %s", slug, o.Slug)
			}
		}
	}
}

func TestFeaturePageUnknown(t *testing.T) {
	rec := httptest.NewRecorder()
	featureTestServer(t).ServeHTTP(rec, httptest.NewRequest("GET", "/features/rockets", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
}
