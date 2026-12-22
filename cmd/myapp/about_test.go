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
		"<title>About AumKeeper — Helping American Businesses Prosper</title>",
		`<meta name="description" content="AumKeeper helps American businesses prosper`,
		`<link rel="canonical" href="https://aumkeeper.com/about">`, `"@type":"AboutPage"`,
		"<h1>When businesses prosper, communities prosper.</h1>", "Our mission", "Compassion in action",
		"What we stand for", "Shared prosperity", "AI recommends. The owner approves.",
		"Available today", "Still being built",
		"Compassion is our foundation.", "Technology is our instrument.", "Shared prosperity is our purpose.",
		`id="start"`, `action="/auth/start"`,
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
	for _, re := range []string{`\$\d`, `(?i)/\s*(month|week)\b`, `(?i)\bspecialists?\b`, `(?i)intelligent (plan|month)`, `(?i)complimentary`, `(?i)guarantee`} {
		if m := regexp.MustCompile(re).FindString(about); m != "" {
			t.Errorf("/about makes a plan or price claim: %q", m)
		}
	}
	if n := strings.Count(about, "<h1"); n != 1 {
		t.Errorf("/about has %d <h1> elements, want 1", n)
	}
	if m := regexp.MustCompile(`(?s)<main.*?</main>`).FindString(about); strings.Contains(m, "<img") {
		t.Error("/about shows an image in <main>; no founder portrait")
	}
	if help := get("/help"); !strings.Contains(help, `href="/about"`) {
		t.Error("the site menu and footer on other public pages do not link /about")
	}
	if sitemap := get("/sitemap.xml"); !strings.Contains(sitemap, "<loc>https://aumkeeper.com/about</loc>") {
		t.Error("/about is not in the sitemap")
	}
}
