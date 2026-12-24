package api

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestAskAumScriptVersion makes every link to ask-aum.js carry the file's
// content hash, as the store's commerce.css does. Static files are cached
// for a week, and with counted versions two changes once took the same
// number without a merge conflict (review of #1412): browsers would have
// kept the old script.
func TestAskAumScriptVersion(t *testing.T) {
	b, err := os.ReadFile("static/js/ask-aum.js")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	want := hex.EncodeToString(sum[:])[:8]
	link := regexp.MustCompile(`/static/js/ask-aum\.js(?:\?v=([0-9A-Za-z]+))?`)
	links := 0
	for _, root := range []string{"handlers", "templates", "../internal/render"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || regexp.MustCompile(`_test\.go$`).MatchString(path) {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, m := range link.FindAllSubmatch(src, -1) {
				links++
				if string(m[1]) != want {
					t.Errorf("%s links ask-aum.js with version %q; the file's version is %s (update the link)", path, m[1], want)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if links < 13 {
		t.Errorf("found %d links to ask-aum.js, want at least 13", links)
	}
}
