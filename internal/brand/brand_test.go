package brand

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestMatchesTokens keeps PDF colors identical to the web tokens.
func TestMatchesTokens(t *testing.T) {
	b, err := os.ReadFile("../../api/static/css/tokens.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	light := css[strings.Index(css, ":root {"):]
	light = light[:strings.Index(light, "}")]
	vals := map[string]string{}
	for _, m := range regexp.MustCompile(`(--[a-z0-9-]+)\s*:\s*(#[0-9a-fA-F]{6})\s*;`).FindAllStringSubmatch(light, -1) {
		vals[m[1]] = strings.ToLower(m[2])
	}
	for name, c := range Tokens {
		if vals[name] != c.Hex() {
			t.Errorf("brand %s is %s but tokens.css has %q", name, c.Hex(), vals[name])
		}
	}
}
