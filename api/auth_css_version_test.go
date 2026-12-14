package api

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"regexp"
	"testing"
)

// TestAuthCSSVersion makes the auth.css link carry the file's content
// hash, as tokens.css does: static files are cached for a week, and an old
// auth.css next to new tokens shows white cards with light text in dark
// mode.
func TestAuthCSSVersion(t *testing.T) {
	b, err := os.ReadFile("static/css/auth.css")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	want := hex.EncodeToString(sum[:])[:8]
	src, err := os.ReadFile("templates/partials/auth_layout.html")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`auth\.css\?v=([0-9a-f]+)`).FindAllStringSubmatch(string(src), -1)
	if len(m) == 0 {
		t.Fatal("auth_layout.html does not link auth.css with a version")
	}
	for _, v := range m {
		if v[1] != want {
			t.Errorf("auth_layout.html links auth.css?v=%s; the file's version is %s (update the link)", v[1], want)
		}
	}
}
