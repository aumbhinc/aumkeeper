package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Pages that opt into the token dark mode take every dark colour from
// tokens.css. A home-made dark palette on top of the tokens is how pages
// drifted apart before (issue 147), so these pages may not bring one back.
func TestDarkReadyPagesHaveNoOwnDarkPalette(t *testing.T) {
	for _, page := range []string{"templates/tasks.html", "templates/schedule.html", "templates/customer_documents.html", "templates/customer_doc_upload.html", "templates/admin.html", "templates/admin_users.html", "templates/billing_admin.html", "templates/feedback_admin.html"} {
		b, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		if !strings.Contains(s, `<html lang="en" class="dark-ready">`) {
			t.Errorf("%s should opt into the token dark mode with class=\"dark-ready\"", page)
		}
		if strings.Contains(s, "prefers-color-scheme:dark") || strings.Contains(s, "prefers-color-scheme: dark") {
			t.Errorf("%s defines its own dark palette; use the tokens in %s", page, tokensFile)
		}
	}
}

// auth.css styles every signed-in page built on auth_head. Its surfaces
// must come from the tokens so those pages can switch to dark mode.
func TestAuthStylesUseTokens(t *testing.T) {
	b, err := os.ReadFile("static/css/auth.css")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(hexColor.FindAll(b, -1)); n != 0 {
		t.Errorf("auth.css has %d hard-coded colors; use the tokens in %s", n, tokensFile)
	}
}

// The online store follows the same tokens in both modes (issue 147):
// every store page opts into dark mode and commerce.css has no palette of
// its own, light or dark.
func TestStorePagesUseTokenDarkMode(t *testing.T) {
	pages, err := filepath.Glob("handlers/commerce_pages/*.html")
	if err != nil || len(pages) == 0 {
		t.Fatalf("store pages: %v (%d found)", err, len(pages))
	}
	for _, page := range pages {
		b, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		// The tag may carry more attributes after the class, such as the
		// store's text size (data-type, #924).
		if s := string(b); strings.Contains(s, "<html") && !strings.Contains(s, `<html lang="en" class="dark-ready"`) {
			t.Errorf("%s should opt into the token dark mode with class=\"dark-ready\"", page)
		}
	}
	b, err := os.ReadFile("static/css/commerce.css")
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); strings.Contains(s, "prefers-color-scheme") || len(hexColor.FindAll(b, -1)) != 0 {
		t.Error("commerce.css brings its own colours; map --commerce-* to the tokens in " + tokensFile)
	}
}
