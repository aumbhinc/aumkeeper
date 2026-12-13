package handlers

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/api"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// featureRenderer parses the real templates, like the feature page tests.
func featureRenderer(t *testing.T) *render.Renderer {
	t.Helper()
	tpl := template.New("").Funcs(api.FuncMap())
	template.Must(tpl.ParseGlob("../templates/*.html"))
	template.Must(tpl.ParseGlob("../templates/partials/*.html"))
	return render.NewRenderer(tpl, false)
}

func TestIndustryPages(t *testing.T) {
	for _, slug := range IndustrySlugs {
		page, ok := IndustryPage(slug)
		if !ok {
			t.Fatalf("no content for %q", slug)
		}
		if len(page.Problems) == 0 || len(page.Benefits) == 0 || len(page.Details) == 0 || len(page.FAQ) == 0 {
			t.Errorf("%s: a section is empty", slug)
		}
		if len(page.Others) != len(FeatureSlugs) {
			t.Errorf("%s: %d feature links, want %d", slug, len(page.Others), len(FeatureSlugs))
		}
	}
	if _, ok := IndustryPage("bakeries"); ok {
		t.Error("an unknown shop type should not have a page")
	}
}

func TestIndustryPagesRender(t *testing.T) {
	r := featureRenderer(t)
	mux := http.NewServeMux()
	mux.Handle("GET /for/{slug}", NewIndustriesHandler(r))
	for _, slug := range IndustrySlugs {
		page, _ := IndustryPage(slug)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/for/"+slug, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", slug, rec.Code)
		}
		body := rec.Body.String()
		workflow := slug == "convenience-stores" || slug == "grocery-stores"
		if strings.Contains(body, `id="industry-workflow-heading"`) != workflow {
			t.Errorf("%s: unexpected workflow visibility", slug)
		}
		if workflow {
			for _, marker := range []string{
				`href="/demo" data-industry-click="/for/` + slug + `/workflow-click/demo"`,
				`href="/tools/profit-margin-calculator" data-industry-click="/for/` + slug + `/workflow-click/tool"`,
				`src="/static/images/sample-checkout.png?`,
			} {
				if !strings.Contains(body, marker) {
					t.Errorf("%s: missing workflow marker %q", slug, marker)
				}
			}
		}
		for _, want := range []string{template.HTMLEscapeString(page.Headline), `action="/auth/start"`, `href="/features/staff"`, "<title>" + template.HTMLEscapeString(page.MetaTitle)} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: page is missing %q", slug, want)
			}
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/for/bakeries", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown shop type: status %d", rec.Code)
	}
}

func TestIndustryPriceFollowsEarlyAccess(t *testing.T) {
	defer func(v bool) { domain.EarlyAccess = v }(domain.EarlyAccess)
	cost := func() string {
		p, _ := IndustryPage("convenience-stores")
		for _, q := range p.FAQ {
			if q.Title == "What does it cost?" {
				return q.Body
			}
		}
		return ""
	}
	domain.EarlyAccess = true
	if !strings.Contains(cost(), "free during early access") {
		t.Errorf("early access: %q", cost())
	}
	domain.EarlyAccess = false
	if strings.Contains(cost(), "early access") {
		t.Errorf("paid plans: %q", cost())
	}
	// The shared content must not change.
	if !strings.Contains(industryPages["convenience-stores"].FAQ[2].Body, "early access") {
		t.Error("IndustryPage changed the shared page content")
	}
}
