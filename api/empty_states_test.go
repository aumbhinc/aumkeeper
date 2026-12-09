package api

import (
	"html/template"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Every list page tells a new business what the list is for and gives one
// clear next step when it is empty (#51). This guards against a page
// shipping an empty state with no way forward.
func TestListPagesHaveEmptyStatesWithAnAction(t *testing.T) {
	pages := []string{
		"customers.html", "products.html", "orders.html", "invoices.html",
		"staffs.html", "tasks.html", "timeclock.html", "timesheet.html",
		"payroll.html", "performance.html", "catalog.html",
	}
	// An element with class "empty" whose contents (up to its closing tag)
	// include a link.
	actionable := regexp.MustCompile(`(?s)class="(?:[^"]* )?empty(?: [^"]*)?"[^>]*>.{0,600}?href=`)
	for _, p := range pages {
		src, err := os.ReadFile(filepath.Join("templates", p))
		if err != nil {
			t.Fatal(err)
		}
		if !actionable.Match(src) {
			t.Errorf("%s: no empty state with a link to the next step", p)
		}
	}
}

// All page templates still parse after copy changes.
func TestTemplatesParse(t *testing.T) {
	tpl := template.New("").Funcs(FuncMap())
	if _, err := tpl.ParseGlob("templates/*.html"); err != nil {
		t.Fatal(err)
	}
	if _, err := tpl.ParseGlob("templates/partials/*.html"); err != nil {
		t.Fatal(err)
	}
}
