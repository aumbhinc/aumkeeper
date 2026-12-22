package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every page links the web app manifest and home-screen icon (#65), either
// through the shared auth_head or by including the shared metadata directly.
func TestEveryPageHasAppMeta(t *testing.T) {
	files, err := filepath.Glob("templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s := string(src)
		if !strings.Contains(s, "</head>") {
			continue
		}
		if !strings.Contains(s, `template "app_meta"`) && !strings.Contains(s, `template "app_meta_static"`) && !strings.Contains(s, `template "auth_head"`) {
			t.Errorf("%s: add {{ template \"app_meta\" . }} to its <head>", f)
		}
	}
	partial, err := os.ReadFile("templates/partials/auth_layout.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(partial), `template "app_meta"`) {
		t.Error("auth_head must include app_meta")
	}
}
