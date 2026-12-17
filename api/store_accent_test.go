package api

import (
	"os"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

// TestStoreAccentContrast checks every Store Studio accent (#923) at WCAG
// AA in light and dark mode: words on the accent fill and its hover, the
// accent as text and links on cards, the page and its own tint. An owner
// can only pick from this set, so no unreadable store can be made.
func TestStoreAccentContrast(t *testing.T) {
	light, dark := tokenBlocks(t)
	css, err := os.ReadFile("static/css/commerce.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, accent := range domain.StoreAccents {
		if accent == domain.StoreAccents[0] {
			continue // the default is the app's own --action, checked in TestTokenContrast
		}
		if !strings.Contains(string(css), `body[data-accent="`+accent+`"]`) {
			t.Errorf("commerce.css has no rule for accent %q", accent)
		}
		fill, hover, soft := "--store-"+accent, "--store-"+accent+"-hover", "--store-"+accent+"-soft"
		for mode, vals := range map[string]map[string]string{"light": light, "dark": dark} {
			for _, p := range [][2]string{
				{"--on-action", fill}, {"--on-action", hover},
				{fill, "--surface"}, {fill, "--canvas"}, {fill, "--bg"}, {fill, soft},
			} {
				fg, bg := vals[p[0]], vals[p[1]]
				if fg == "" || bg == "" {
					t.Errorf("%s: missing token %s or %s", mode, p[0], p[1])
					continue
				}
				if got := contrast(t, fg, bg); got < 4.5 {
					t.Errorf("%s: %s %s on %s %s is %.2f:1, need 4.5:1", mode, p[0], fg, p[1], bg, got)
				}
			}
		}
	}
}
