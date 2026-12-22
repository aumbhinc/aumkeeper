package repository

import (
	"strings"
	"testing"
)

func TestSlugFromName(t *testing.T) {
	for in, want := range map[string]string{
		"Kramer Glass":                 "kramer-glass",
		"  KRAMER'S GLASS!  ":          "kramers-glass",
		"Jared’s Glass & Tint":         "jareds-glass-and-tint",
		"Café 21":                      "caf-21",
		"---":                          "",
		"商店":                           "",
		"Shop":                         "",
		"admin":                        "",
		strings.Repeat("a", 80):        strings.Repeat("a", 63),
		strings.Repeat("a", 62) + " b": strings.Repeat("a", 62),
	} {
		if got := SlugFromName(in); got != want {
			t.Errorf("SlugFromName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSlugCandidates(t *testing.T) {
	c := slugCandidates("kramer-glass", 7)
	if c[0] != "kramer-glass" || c[1] != "kramer-glass-2" || c[len(c)-1] != "store-7" {
		t.Fatalf("candidates %v", c)
	}
	if got := slugCandidates("", 42); got[0] != "store-42" {
		t.Fatalf("no base: %v", got[:2])
	}
	long := strings.Repeat("a", 63)
	for _, s := range slugCandidates(long, 1) {
		if len(s) > 63 || strings.HasSuffix(s, "-") || strings.HasPrefix(s, "-") {
			t.Fatalf("bad candidate %q", s)
		}
	}
}
