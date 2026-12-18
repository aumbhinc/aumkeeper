package api

// The shared floating-button stack (#892): every floating control takes its
// place from the tokens in tokens.css, and those tokens include the bottom
// safe-area inset. The browser test TestFloatingButtonsOnPhones
// (cmd/myapp) checks the result on real pages.

import (
	"os"
	"strings"
	"testing"
)

func TestFloatingControlsUseTheSharedStack(t *testing.T) {
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	tokens := read(tokensFile)
	for _, want := range []string{
		"--fab-safe: env(safe-area-inset-bottom, 0px);",
		"--fab-slot-1: calc(84px + var(--fab-lift) + var(--fab-safe));",
		"--fab-room: calc(156px + var(--fab-lift) + var(--fab-safe));",
		":root, body {",
	} {
		if !strings.Contains(tokens, want) {
			t.Errorf("%s: missing %q", tokensFile, want)
		}
	}
	for path, wants := range map[string][]string{
		"static/js/ask-aum.js":                    {"bottom:var(--fab-slot-1,", "height:var(--fab-room,"},
		"templates/partials/feedback_widget.html": {"bottom:var(--fab-slot-2,", `body:has([data-fab="page"]) .fb-fab{bottom:var(--fab-slot-3,`, `data-fab="feedback"`},
		"templates/schedule.html":                 {".sc-fab{position:fixed;right:var(--fab-edge,16px);bottom:var(--fab-slot-2);", `data-fab="page"`, "data-fab-bar", "body:has(.sc-pub){--fab-lift:"},
	} {
		src := read(path)
		for _, want := range wants {
			if !strings.Contains(src, want) {
				t.Errorf("%s: missing %q; floating controls must use the shared stack in tokens.css", path, want)
			}
		}
	}
}
