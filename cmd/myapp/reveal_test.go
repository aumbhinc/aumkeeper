package main

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/render"
)

// Sections must be readable without the reveal animation: the page's
// content is visible by default, and only html.js hides reveal sections
// until they scroll into view (#396).
func TestRevealSectionsAreVisibleByDefault(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	for _, path := range []string{"/", "/features/orders"} {
		var h http.Handler
		if path == "/" {
			h = handlers.NewHomeHandler(r)
		} else {
			h = handlers.NewFeaturesHandler(r)
		}
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if path != "/" {
			req.SetPathValue("module", "orders")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		body := rec.Body.String()

		if !regexp.MustCompile(`class="[^"]*\breveal\b`).MatchString(body) {
			t.Fatalf("%s has no reveal sections to check", path)
		}
		if regexp.MustCompile(`(^|[}\s])\.reveal\s*\{[^}]*opacity:\s*0`).MatchString(body) {
			t.Errorf("%s hides reveal sections without the js class", path)
		}
		if !strings.Contains(body, ".js .reveal:not(.in){opacity:0") {
			t.Errorf("%s: hidden state is not limited to html.js", path)
		}
		if !strings.Contains(body, `classList.add("js")`) || !strings.Contains(body, "showAll") {
			t.Errorf("%s: script does not set js or fall back to showing everything", path)
		}
	}
}
