package main

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

// TestPublicAboutPage checks the company introduction (issue 731): it is
// public, findable (title, description, canonical, sitemap) and linked
// from the site menu and footer, and it makes no plan or price claims
// while the plan definitions are still being built (#730).
func TestPublicAboutPage(t *testing.T) {
	app := buildRoutes(render.NewRenderer(loadTemplates(t), false), nil)
	get := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	about := get("/about")
	for _, want := range []string{
		"<title>About AumKeeper", `<meta name="description" content="AumKeeper helps independent American businesses`,
		`<link rel="canonical" href="https://aumkeeper.com/about">`, `"@type":"AboutPage"`,
		"<h1>Your business. Under control.</h1>", "Our mission", "What AumKeeper does today", "AI recommends. You decide.",
		"What we stand for", "Profitability", "Humanity", `id="start"`, `action="/auth/start"`,
		`href="/about" aria-current="page"`,
	} {
		if !strings.Contains(about, want) {
			t.Errorf("/about is missing %q", want)
		}
	}
	// The page itself makes no prices or plan offers; only the shared
	// sign-up form carries the canonical offer (#731), so its note is left
	// out of this check.
	about = regexp.MustCompile(`(?s)<p class="fine">.*?</p>`).ReplaceAllString(about, "")
	for _, re := range []string{`\$\d`, `(?i)/\s*(month|week)\b`, `(?i)\bspecialist\b`, `(?i)intelligent (plan|month)`, `(?i)complimentary`} {
		if m := regexp.MustCompile(re).FindString(about); m != "" {
			t.Errorf("/about makes a plan or price claim: %q", m)
		}
	}
	if help := get("/help"); !strings.Contains(help, `href="/about"`) {
		t.Error("the site menu and footer on other public pages do not link /about")
	}
	if sitemap := get("/sitemap.xml"); !strings.Contains(sitemap, "<loc>https://aumkeeper.com/about</loc>") {
		t.Error("/about is not in the sitemap")
	}
}
