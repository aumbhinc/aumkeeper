package api

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// darkMediaQuery matches a CSS dark-mode block. A <meta media="..."> for
// the browser's theme colour is fine and does not match.
var darkMediaQuery = regexp.MustCompile(`@media[^{]*prefers-color-scheme:\s*dark`)

// TestEveryDarkReadyPageUsesTokenDarkMode checks every page that opts into
// the token dark mode, not only the ones listed in
// TestDarkReadyPagesHaveNoOwnDarkPalette: once a page says
// class="dark-ready", all of its dark colours come from tokens.css.
func TestEveryDarkReadyPageUsesTokenDarkMode(t *testing.T) {
	var pages []string
	for _, pattern := range []string{"templates/*.html", "handlers/commerce_pages/*.html"} {
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, files...)
	}
	found := 0
	for _, page := range pages {
		b, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		if !strings.Contains(s, `class="dark-ready"`) {
			continue
		}
		found++
		if darkMediaQuery.MatchString(s) {
			t.Errorf("%s is dark-ready but defines its own dark colours; use the tokens in %s", page, tokensFile)
		}
	}
	if found == 0 {
		t.Fatal("no dark-ready pages found; is the test running from the api directory?")
	}
}
