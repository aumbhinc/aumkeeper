package api

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// These partials take their dark colours from tokens.css only, which
// applies on dark-ready pages. A page that includes one without opting in
// would show the partial in light colours in dark mode.
var tokenOnlyPartials = regexp.MustCompile(`\{\{-?\s*template\s+"(app_nav|staff_tabs|orders_tabs|customers_tabs|products_tabs|section_tabs_style|workspace_form_theme|feedback_widget|record_form_styles|checklist_styles|checklist_cards)"`)

func TestTokenOnlyPartialsAreOnDarkReadyPages(t *testing.T) {
	files, err := filepath.Glob("templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		if !strings.Contains(s, "<html") {
			continue
		}
		if m := tokenOnlyPartials.FindStringSubmatch(s); m != nil && !strings.Contains(s, `class="dark-ready"`) {
			t.Errorf("%s includes %q but is not dark-ready; add class=\"dark-ready\" to its <html>", f, m[1])
		}
	}
}
