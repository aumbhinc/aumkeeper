package api

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestTypeStandard enforces docs/type-and-layout.md on every template and
// stylesheet: one font (the tokens), no all caps, nothing under 13px, and
// inputs at least 16px so iPhones don't zoom the page.
func TestTypeStandard(t *testing.T) {
	var files []string
	for _, pattern := range []string{"templates/*.html", "templates/partials/*.html", "handlers/commerce_pages/*.html", "static/css/*.css"} {
		m, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	var (
		uppercase = regexp.MustCompile(`text-transform:\s*uppercase`)
		size      = regexp.MustCompile(`font-size:\s*([\d.]+)(px|rem|em)\b`)
		family    = regexp.MustCompile(`font-family:\s*([^;}]+)`)
		shorthand = regexp.MustCompile(`\bfont:\s*([^;}]+)`)
		rule      = regexp.MustCompile(`([^{}]*)\{([^{}]*)\}`)
		field     = regexp.MustCompile(`\b(input|select|textarea)\b`)
	)
	allowedFamily := func(v string) bool {
		v = strings.TrimSpace(v)
		low := strings.ToLower(v)
		return strings.HasPrefix(v, "var(--font") || v == "inherit" || v == "initial" ||
			strings.Contains(low, "mono") || strings.Contains(low, "consolas") || strings.Contains(low, "menlo")
	}
	px := func(n float64, unit string) float64 {
		if unit == "px" {
			return n
		}
		return n * 16
	}
	for _, f := range files {
		if filepath.Base(f) == "tokens.css" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		if uppercase.MatchString(src) {
			t.Errorf("%s: text-transform: uppercase; use sentence case (docs/type-and-layout.md)", f)
		}
		for _, m := range size.FindAllStringSubmatch(src, -1) {
			n, _ := strconv.ParseFloat(m[1], 64)
			if px(n, m[2]) < 13 {
				t.Errorf("%s: %s is under 13px", f, m[0])
			}
		}
		for _, m := range family.FindAllStringSubmatch(src, -1) {
			if !allowedFamily(m[1]) {
				t.Errorf("%s: font-family %q; use var(--font)", f, strings.TrimSpace(m[1]))
			}
		}
		for _, m := range shorthand.FindAllStringSubmatch(src, -1) {
			v := m[1]
			if strings.Contains(v, "var(--font") || strings.TrimSpace(v) == "inherit" {
				continue
			}
			for _, w := range []string{"sans-serif", "system-ui", "-apple-system", "Inter", "Arial", "Helvetica", "serif"} {
				if strings.Contains(v, w) {
					t.Errorf("%s: font shorthand names a font (%q); use var(--font)", f, strings.TrimSpace(v))
					break
				}
			}
		}
		for _, m := range rule.FindAllStringSubmatch(src, -1) {
			if !field.MatchString(m[1]) {
				continue
			}
			for _, s := range size.FindAllStringSubmatch(m[2], -1) {
				n, _ := strconv.ParseFloat(s[1], 64)
				if s[2] != "em" && px(n, s[2]) < 16 {
					t.Errorf("%s: %s sets %s on a form field; inputs need 16px", f, strings.TrimSpace(m[1]), s[0])
				}
			}
		}
	}
}
