package api

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"regexp"
	"testing"
)

// TestCommerceCSSVersion makes the store's commerce.css link carry the
// file's content hash, as tokens.css and auth.css do: static files are
// cached for a week, so a change without a new version never reaches
// customers' browsers.
func TestCommerceCSSVersion(t *testing.T) {
	b, err := os.ReadFile("static/css/commerce.css")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	want := hex.EncodeToString(sum[:])[:8]
	src, err := os.ReadFile("handlers/commerce_pages/partials.html")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`commerce\.css\?v=([0-9a-f]+)`).FindAllStringSubmatch(string(src), -1)
	if len(m) == 0 {
		t.Fatal("commerce_pages/partials.html does not link commerce.css with a version")
	}
	for _, v := range m {
		if v[1] != want {
			t.Errorf("commerce_pages/partials.html links commerce.css?v=%s; the file's version is %s (update the link)", v[1], want)
		}
	}
}
