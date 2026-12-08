package handlers

import "testing"

func TestMailAppFor(t *testing.T) {
	for email, want := range map[string]string{
		"maya@gmail.com":        "Open Gmail",
		"Maya@GoogleMail.com":   "Open Gmail",
		"jo@hotmail.com":        "Open Outlook",
		"kim@icloud.com":        "Open iCloud Mail",
		"owner@lotusbakery.com": "",
		"not-an-email":          "",
	} {
		if got := mailAppFor(email).Label; got != want {
			t.Errorf("%s: %q, want %q", email, got, want)
		}
	}
}
