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

// #1326: line and paragraph separators and text-direction controls in the
// name, phone or note are refused next to their field, so text the owner
// reads in the pickup task and emails shows what was typed.
func TestContactProblemsFormattingCharacters(t *testing.T) {
	ok := checkoutForm{Name: "Ana Lee", Email: "a@example.com", Phone: "555 010 0100", Note: "No onions"}
	bad := map[string]string{
		"line separator":      "\u2028",
		"paragraph separator": "\u2029",
		"right-to-left":       "\u202e",
		"embedding":           "\u202a",
		"pop":                 "\u202c",
		"isolate":             "\u2066",
		"pop isolate":         "\u2069",
		"left-to-right mark":  "\u200e",
		"right-to-left mark":  "\u200f",
		"arabic letter mark":  "\u061c",
		"C1 control":          "\u0085",
		"escape":              "\x1b",
	}
	for name, r := range bad {
		for field, f := range map[string]checkoutForm{
			"name":  {Name: "Ana" + r + "Lee", Email: ok.Email, Phone: ok.Phone, Note: ok.Note},
			"phone": {Name: ok.Name, Email: ok.Email, Phone: "555" + r + "0100", Note: ok.Note},
			"note":  {Name: ok.Name, Email: ok.Email, Phone: ok.Phone, Note: "No" + r + "onions"},
		} {
			problems := contactProblems(f)
			if len(problems) != 1 || problems[0].Field != field {
				t.Errorf("%s in %s: problems = %+v", name, field, problems)
			}
		}
	}
	// Joiners stay allowed: some names and emoji need them.
	for _, s := range []string{"Ana Lee", "Nar\u200cges", "Zoë", "Family \U0001F468\u200d\U0001F469\u200d\U0001F467"} {
		if problems := contactProblems(checkoutForm{Name: s, Email: ok.Email, Phone: ok.Phone, Note: s}); len(problems) != 0 {
			t.Errorf("%q: problems = %+v", s, problems)
		}
	}
}
