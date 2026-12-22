package main

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/growth"
	"aumkeeper/internal/render"
)

// /connect (#1176) is one public link for a remote prospect or owner: try
// the demo, see their kind of shop, set up on any device, get help, and
// learn how owner-controlled support access works. Features that do not
// exist yet are listed as not available, never offered as if they work.
func TestConnectPage(t *testing.T) {
	app := buildRoutes(render.NewRenderer(loadTemplates(t), false), nil)
	get := func(path string) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}

	t.Setenv("SUPPORT_EMAIL", "")
	t.Setenv("SALES_EMAIL", "")
	t.Setenv("SUPPORT_REPLY_TIME", "")
	code, body := get("/connect")
	if code != http.StatusOK {
		t.Fatalf("/connect: %d", code)
	}
	for _, want := range []string{
		`<link rel="canonical" href="https://aumkeeper.com/connect">`,
		`href="/#start"`,
		`href="/demo"`, `href="/demo/store"`, `href="/help"`,
		`href="/for/convenience-stores"`, `href="/for/smoke-shops"`, `href="/for/wholesale-distributors"`,
		`Restaurants<span class="tag">Coming soon</span>`,
		`id="coming-soon"`, "Screen sharing inside AumKeeper.",
		"We will never ask for your password.",
		"They can never publish your store, change selling prices, turn on ordering or create orders.",
		`<script data-journey data-page="connect">`,
		`href="/connect" aria-current="page"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/connect missing %q", want)
		}
	}
	// The guide works without a configured inbox and uses the public simulator.
	guide := regexp.MustCompile(`(?s)<article class="step" id="training">.*?</article>`).FindString(body)
	if !strings.Contains(body, `href="#training"`) || guide == "" {
		t.Fatal("missing training link or destination")
	}
	_, demo := get("/demo")
	for _, label := range []string{"Bottles to sell", "Cash total", "Record sample sale", "Reset demo"} {
		if !strings.Contains(guide, label) || !strings.Contains(demo, label) {
			t.Errorf("guide and demo must agree on %q", label)
		}
	}
	for _, want := range []string{`href="/demo"`, "$7.00", "10 bottles remaining", "Stop sharing before opening email"} {
		if !strings.Contains(guide, want) {
			t.Errorf("training missing %q", want)
		}
	}
	if strings.Contains(body, "mailto:") {
		t.Error("without a support inbox the page must not show an email link")
	}
	if !growth.ValidPath("connect") {
		t.Error(`"connect" is not an allowed journey entry path`)
	}

	// Every AumKeeper page the hub links to opens.
	for _, m := range regexp.MustCompile(`href="(/[a-z0-9/-]*)"`).FindAllStringSubmatch(body, -1) {
		if c, _ := get(m[1]); c != http.StatusOK {
			t.Errorf("/connect links %s, which answers %d", m[1], c)
		}
	}

	t.Setenv("SUPPORT_EMAIL", "help@aumkeeper.test")
	t.Setenv("SUPPORT_REPLY_TIME", "one business day")
	_, body = get("/connect")
	for _, want := range []string{
		"mailto:help@aumkeeper.test?subject=AumKeeper%20Connect",
		"(we reply within one business day)",
		"mailto:help@aumkeeper.test?subject=AumKeeper%20live%20demo&amp;body=Device",
		"Wait for confirmation before joining.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/connect with an inbox missing %q", want)
		}
	}

	if _, sitemap := get("/sitemap.xml"); !strings.Contains(sitemap, "<loc>https://aumkeeper.com/connect</loc>") {
		t.Error("sitemap does not list /connect")
	}
	if _, help := get("/help"); !strings.Contains(help, `href="/connect"`) {
		t.Error("the footer on other public pages does not link /connect")
	}
	if handlers.PublicPages()["/connect"] == "" {
		t.Error("the website helper cannot link /connect")
	}
	if c, _ := get("/connect?x=1"); c != http.StatusOK {
		t.Errorf("/connect with a query string: %d", c)
	}
}
