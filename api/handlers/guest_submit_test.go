package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGuestSubmitDisabled(t *testing.T) {
	w := httptest.NewRecorder()
	NewGuestSubmitHandler(nil, nil, false, nil, "").ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/shop/test/cart/checkout", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", w.Code)
	}
}

func TestContactProblemsName(t *testing.T) {
	for name, tt := range map[string]struct {
		in      string
		wantErr bool
	}{
		"accents and apostrophe": {"Zoë O'Brien-García", false},
		"line break and link":    {"A\nSee it: http://x", true},
		"carriage return":        {"A\rB", true},
		"tab":                    {"A\tB", true},
		"empty":                  {"", true},
		"line separator":         {"Ana\u2028Paid", true},
		"right-to-left override": {"Ana \u202eeerf", true},
	} {
		var got bool
		for _, p := range contactProblems(checkoutForm{Name: tt.in, Email: "a@example.com", Phone: "555 010 0100"}) {
			if p.Field == "name" {
				got = true
			}
			if p.Field != "name" {
				t.Errorf("%s: unexpected %s problem", name, p.Field)
			}
		}
		if got != tt.wantErr {
			t.Errorf("%s: name error = %t, want %t", name, got, tt.wantErr)
		}
	}
}

// The phone check allows only digits and "+ .()-", so a line break is
// already refused.
func TestContactProblemsPhoneRefusesLineBreak(t *testing.T) {
	var got bool
	for _, p := range contactProblems(checkoutForm{Name: "Ana", Email: "a@example.com", Phone: "555 010 0100\nSee it: http://x"}) {
		got = got || p.Field == "phone"
	}
	if !got {
		t.Error("a phone number with a line break was accepted")
	}
}

// #1302: the note for the store is optional, one line, up to 200 characters.
func TestContactProblemsNote(t *testing.T) {
	for name, tt := range map[string]struct {
		in      string
		wantErr bool
	}{
		"empty":           {"", false},
		"ordinary":        {"No onions, extra napkins", false},
		"200 characters":  {strings.Repeat("é", 200), false},
		"201 characters":  {strings.Repeat("a", 201), true},
		"line break":      {"No onions\nSee it: http://x", true},
		"carriage return": {"A\rB", true},
	} {
		var got bool
		for _, p := range contactProblems(checkoutForm{Name: "Ana", Email: "a@example.com", Phone: "555 010 0100", Note: tt.in}) {
			if p.Field != "note" {
				t.Errorf("%s: unexpected %s problem", name, p.Field)
			}
			got = got || p.Field == "note"
		}
		if got != tt.wantErr {
			t.Errorf("%s: note error = %t, want %t", name, got, tt.wantErr)
		}
	}
}
