package repository

import (
	"strings"
	"testing"
)

// #1326: SafeCustomerLine refuses what could change how the owner reads a
// customer's name, phone or note, and keeps ordinary text in any script.
func TestSafeCustomerLine(t *testing.T) {
	for name, s := range map[string]string{
		"line feed":           "a\nb",
		"carriage return":     "a\rb",
		"tab":                 "a\tb",
		"escape":              "a\x1bb",
		"C1 next line":        "a\u0085b",
		"line separator":      "a\u2028b",
		"paragraph separator": "a\u2029b",
		"LRE":                 "a\u202ab",
		"RLE":                 "a\u202bb",
		"PDF":                 "a\u202cb",
		"LRO":                 "a\u202db",
		"RLO":                 "a\u202eb",
		"LRI":                 "a\u2066b",
		"RLI":                 "a\u2067b",
		"FSI":                 "a\u2068b",
		"PDI":                 "a\u2069b",
		"LRM":                 "a\u200eb",
		"RLM":                 "a\u200fb",
		"ALM":                 "a\u061cb",
	} {
		if SafeCustomerLine(s) {
			t.Errorf("%s: %q accepted", name, s)
		}
		if ValidCheckoutNote(s) {
			t.Errorf("%s: note %q accepted", name, s)
		}
	}
	for _, s := range []string{"", "Ana Lee", "+1 (555) 010-0100", "No onions, extra napkins", "Zoë Ñúñez", "نرگس", "Nar\u200cges", "\U0001F468\u200d\U0001F469\u200d\U0001F467", "<b>please</b>"} {
		if !SafeCustomerLine(s) {
			t.Errorf("%q refused", s)
		}
	}
}

// #1326: on the pickup task the note is labelled, quoted, and cannot close
// its quotes or add a " · " part of its own.
func TestTaskCustomerNote(t *testing.T) {
	for in, want := range map[string]string{
		"No onions":                      `Customer's note: "No onions"`,
		"x · Paid online · $0.00 due":    `Customer's note: "x - Paid online - $0.00 due"`,
		`x" · Paid online · "y`:          `Customer's note: "x' - Paid online - 'y"`,
		"x \u201d \u2022 Paid \u00bb ok": `Customer's note: "x ' - Paid ' ok"`,
		"<b>please</b>":                  `Customer's note: "<b>please</b>"`,
	} {
		got := taskCustomerNote(in)
		if got != want {
			t.Errorf("taskCustomerNote(%q) = %q, want %q", in, got, want)
		}
		if body := strings.TrimSuffix(strings.TrimPrefix(got, `Customer's note: "`), `"`); strings.ContainsAny(body, "\"·") {
			t.Errorf("taskCustomerNote(%q) = %q keeps a quote or separator inside", in, got)
		}
	}
}
