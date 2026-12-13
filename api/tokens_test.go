package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Checks for the design tokens (docs/color.md, docs/type-and-layout.md).

const tokensFile = "static/css/tokens.css"

var updateColorBaseline = flag.Bool("update-color-baseline", false, "rewrite testdata/color_baseline.json from the current templates")

// tokenBlocks returns the light (:root) and dark (:root.dark-ready) values.
func tokenBlocks(t *testing.T) (light, dark map[string]string) {
	t.Helper()
	b, err := os.ReadFile(tokensFile)
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	block := func(start string) map[string]string {
		i := strings.Index(css, start)
		if i < 0 {
			t.Fatalf("%s: no %q block", tokensFile, start)
		}
		body := css[i+len(start):]
		body = body[:strings.Index(body, "}")]
		vals := map[string]string{}
		for _, m := range regexp.MustCompile(`(--[a-z0-9-]+)\s*:\s*([^;]+);`).FindAllStringSubmatch(body, -1) {
			vals[m[1]] = strings.TrimSpace(m[2])
		}
		return vals
	}
	light = block(":root {")
	dark = block(":root.dark-ready {")
	for k, v := range light {
		if _, ok := dark[k]; !ok {
			dark[k] = v
		}
	}
	return light, dark
}

func luminance(t *testing.T, hexColor string) float64 {
	t.Helper()
	h := strings.TrimPrefix(hexColor, "#")
	if len(h) != 6 {
		t.Fatalf("token value %q is not a #rrggbb color", hexColor)
	}
	var l float64
	for i, w := range []float64{0.2126, 0.7152, 0.0722} {
		n, err := strconv.ParseUint(h[i*2:i*2+2], 16, 8)
		if err != nil {
			t.Fatal(err)
		}
		c := float64(n) / 255
		if c <= 0.03928 {
			c /= 12.92
		} else {
			c = math.Pow((c+0.055)/1.055, 2.4)
		}
		l += w * c
	}
	return l
}

func contrast(t *testing.T, a, b string) float64 {
	la, lb := luminance(t, a), luminance(t, b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// TestTokenContrast keeps every documented pairing at WCAG AA, in light
// and dark mode.
func TestTokenContrast(t *testing.T) {
	light, dark := tokenBlocks(t)
	pairs := []struct {
		fg, bg string
		min    float64
	}{
		{"--text", "--bg", 4.5}, {"--text", "--bg-2", 4.5},
		{"--text-muted", "--bg", 4.5}, {"--text-muted", "--bg-2", 4.5},
		{"--text", "--canvas", 4.5}, {"--text", "--surface", 4.5}, {"--text", "--fill", 4.5},
		{"--text-muted", "--canvas", 4.5}, {"--text-muted", "--surface", 4.5}, {"--text-muted", "--fill", 4.5},
		{"--action", "--surface", 4.5}, {"--action", "--canvas", 4.5},
		{"--problem", "--surface", 4.5}, {"--soon", "--surface", 4.5}, {"--done", "--surface", 4.5},
		{"--on-status", "--done", 4.5}, {"--on-status", "--problem", 4.5}, {"--on-status", "--soon", 4.5},
		{"--on-action", "--action", 4.5}, {"--on-action", "--action-hover", 4.5},
		{"--action", "--bg", 4.5}, {"--action", "--action-soft", 4.5},
		{"--brand", "--bg", 4.5},
		{"--on-win", "--win", 4.5}, {"--on-win-soft", "--win-soft", 4.5},
		{"--problem", "--problem-soft", 4.5}, {"--problem", "--bg", 4.5},
		{"--soon", "--soon-soft", 4.5}, {"--soon", "--bg", 4.5},
		{"--done", "--done-soft", 4.5}, {"--done", "--bg", 4.5},
		{"--review", "--review-soft", 4.5}, {"--review", "--bg", 4.5},
		{"--field-border", "--bg", 3}, {"--focus", "--bg", 3},
		{"--chart-1", "--bg", 3}, {"--chart-2", "--bg", 3}, {"--chart-3", "--bg", 3},
		{"--chart-4", "--bg", 3}, {"--chart-5", "--bg", 3},
	}
	for mode, vals := range map[string]map[string]string{"light": light, "dark": dark} {
		for _, p := range pairs {
			fg, bg := vals[p.fg], vals[p.bg]
			if fg == "" || bg == "" {
				t.Errorf("%s: missing token %s or %s", mode, p.fg, p.bg)
				continue
			}
			if mode == "dark" && strings.HasPrefix(p.fg, "--chart") {
				continue // charts are drawn on light panels in both modes for now
			}
			if got := contrast(t, fg, bg); got < p.min {
				t.Errorf("%s: %s %s on %s %s is %.2f:1, need %.1f:1", mode, p.fg, fg, p.bg, bg, got, p.min)
			}
		}
	}
}

// TestTokensVersion makes every link to tokens.css carry the file's
// content hash, so a change reaches browsers despite week-long caching.
func TestTokensVersion(t *testing.T) {
	b, err := os.ReadFile(tokensFile)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	want := hex.EncodeToString(sum[:])[:8]
	re := regexp.MustCompile(`tokens\.css\?v=([0-9a-f]+)`)
	for _, f := range []string{"templates/partials/app_meta.html", "templates/partials/site.html", "handlers/commerce_pages/partials.html"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m := re.FindAllStringSubmatch(string(src), -1)
		if len(m) == 0 {
			t.Errorf("%s does not link tokens.css", f)
		}
		for _, v := range m {
			if v[1] != want {
				t.Errorf("%s links tokens.css?v=%s; the file's version is %s (update the link)", f, v[1], want)
			}
		}
	}
}

// hexColor finds hard-coded colors in CSS and in data: URIs.
var hexColor = regexp.MustCompile(`(?:[:\s,(]#|%23)[0-9a-fA-F]{3}(?:[0-9a-fA-F]{3})?(?:[0-9a-fA-F]{2})?\b`)

func templateColorCounts(t *testing.T) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, pattern := range []string{"templates/*.html", "templates/partials/*.html", "handlers/commerce_pages/*.html", "static/css/*.css"} {
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if f == tokensFile {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if n := len(hexColor.FindAll(b, -1)); n > 0 {
				counts[filepath.ToSlash(f)] = n
			}
		}
	}
	return counts
}

// TestNoNewHardcodedColors is a ratchet: pages may only lose hard-coded
// colors as they move to tokens. A new page starts at zero. When you
// remove colors, run go test ./api -run TestNoNewHardcodedColors
// -update-color-baseline to lock in the lower count.
func TestNoNewHardcodedColors(t *testing.T) {
	const baselineFile = "testdata/color_baseline.json"
	counts := templateColorCounts(t)
	if *updateColorBaseline {
		b, _ := json.MarshalIndent(counts, "", "  ")
		if err := os.WriteFile(baselineFile, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	b, err := os.ReadFile(baselineFile)
	if err != nil {
		t.Fatal(err)
	}
	var baseline map[string]int
	if err := json.Unmarshal(b, &baseline); err != nil {
		t.Fatal(err)
	}
	files := make([]string, 0, len(counts))
	for f := range counts {
		files = append(files, f)
	}
	sort.Strings(files)
	for _, f := range files {
		if counts[f] > baseline[f] {
			t.Errorf("%s has %d hard-coded colors (allowed %d). Use the tokens in %s (docs/color.md).", f, counts[f], baseline[f], tokensFile)
		}
	}
}
