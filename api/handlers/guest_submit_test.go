package handlers

import (
	"net/http"
	"net/http/httptest"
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
