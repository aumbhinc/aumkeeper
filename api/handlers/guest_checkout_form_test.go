package handlers

import (
	"bytes"
	"strings"
	"testing"
)

func TestGuestCheckoutTemplateOrderForm(t *testing.T) {
	render := func(canSubmit bool) string {
		view := struct {
			Slug, StoreName string
			Lines           []cartLine
			Subtotal, Tax   int64
			Total           int64
			Quote           string
			CanSubmit       bool
		}{Slug: "shop", StoreName: "Shop", Total: 500, Quote: "quote-token", CanSubmit: canSubmit}
		var buf bytes.Buffer
		if err := commercePages.ExecuteTemplate(&buf, "guest_checkout.html", view); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}

	live := render(true)
	for _, want := range []string{`<form method="post"`, `name="quote" value="quote-token"`, `name="email" type="email"`, `class="commerce-button" type="submit"`} {
		if !strings.Contains(live, want) {
			t.Errorf("live form missing %q", want)
		}
	}
	if strings.Contains(live, `id="preview-note"`) || strings.Contains(live, `disabled aria-describedby`) {
		t.Error("live form still shows the preview state")
	}

	preview := render(false)
	if strings.Contains(preview, `<form method="post"`) || !strings.Contains(preview, `disabled aria-describedby="preview-note"`) {
		t.Error("preview page should not offer a submit form")
	}
}
