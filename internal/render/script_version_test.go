package render

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Browsers keep a script for a week under its address, so a changed
// ask-aum.js needs a new one: the start of its SHA-256 (#1583).
func TestAumButtonVersionFollowsItsScript(t *testing.T) {
	js, err := os.ReadFile("../../api/static/js/ask-aum.js")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%x", sha256.Sum256(js))[:8]
	ref := regexp.MustCompile(`ask-aum\.js\?v=([0-9a-f]+)`)
	pages := 0
	for _, dir := range []string{".", "../../api"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || (filepath.Ext(path) != ".go" && filepath.Ext(path) != ".html") {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, m := range ref.FindAllSubmatch(b, -1) {
				pages++
				if string(m[1]) != want {
					t.Errorf("%s asks for version %s, want %s", path, m[1], want)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if pages == 0 {
		t.Error("no page loads ask-aum.js with a version")
	}
}
