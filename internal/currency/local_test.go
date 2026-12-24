package currency

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func TestPhone(t *testing.T) {
	for _, tc := range []struct{ country, in, want string }{
		{"US", "(555) 123-4567", "555-123-4567"},
		{"US", "+1 555.123.4567", "555-123-4567"},
		{"", "5551234567", "555-123-4567"},
		{"US", "555-0100", ""},
		{"US", "155-123-4567", ""},
		{"US", "555-CALL-NOW", ""},
		{"US", "+977 9812345678", ""},
		{"NP", "9812345678", "+977 9812345678"},
		{"NP", "+977 981-234-5678", "+977 9812345678"},
		{"NP", "+977-9812345678", "+977 9812345678"},
		{"NP", "009779812345678", "+977 9812345678"},
		{"NP", "9779812345678", "+977 9812345678"},
		{"NP", "09812345678", "+977 9812345678"},
		{"NP", "9771234567", "+977 9771234567"}, // a mobile that starts with 977
		{"NP", "01-4123456", "+977 14123456"},
		{"NP", "+977 1 4123456", "+977 14123456"},
		{"NP", "061-523456", "+977 61523456"},
		{"NP", "555-123-4567", ""},
		{"NP", "+1 555 123 4567", ""},
		{"NP", "+91 98123 45678", ""},
		{"NP", "98123", ""},
		{"NP", "98123x5678", ""},
		{"NP", "", ""},
	} {
		got, ok := LocalFor(tc.country).Phone(tc.in)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%s %q = %q, %v; want %q", tc.country, tc.in, got, ok, tc.want)
		}
		if ok { // saving a saved number again must not change it
			if again, ok := LocalFor(tc.country).Phone(got); !ok || again != got {
				t.Errorf("%s %q read again = %q, %v", tc.country, got, again, ok)
			}
		}
	}
}

func TestEveryCountryHasLocalRules(t *testing.T) {
	for code := range countries {
		l, ok := locals[code]
		if !ok || l.phone == nil || l.postal == nil || len(l.Regions) == 0 {
			t.Errorf("%s has incomplete rules", code)
			continue
		}
		if !l.ValidPostal(l.PostalExample) {
			t.Errorf("%s refuses its own postal example %q", code, l.PostalExample)
		}
		if _, ok := l.Phone(l.PhoneExample); !ok {
			t.Errorf("%s refuses its own phone example %q", code, l.PhoneExample)
		}
		for _, zone := range []string{l.TimeZone, l.OldTimeZone} {
			if zone == "" {
				continue
			}
			loc, err := time.LoadLocation(zone)
			if err != nil {
				t.Errorf("%s: %v", code, err)
			} else if _, offset := time.Date(2026, 12, 23, 0, 0, 0, 0, loc).Zone(); code == "NP" && offset != 5*3600+45*60 {
				t.Errorf("%s is %d seconds from UTC", zone, offset)
			}
		}
	}
}

// Nepal stays hidden from owners until the rest of #1332 is live.
func TestOffer(t *testing.T) {
	if Offered("NP") || !Offered("US") || Offered("XX") || Offered("") {
		t.Fatal("only the United States is offered by default")
	}
	undo, ok := Offer("NP")
	if !ok || !Offered("NP") || len(OfferedCountries()) != 2 {
		t.Fatal("Offer did not switch Nepal on")
	}
	undo()
	if Offered("NP") || len(OfferedCountries()) != 1 {
		t.Fatal("undo did not switch Nepal off")
	}
	if _, ok := Offer("XX"); ok || Offered("XX") {
		t.Fatal("an unregistered country can't be offered")
	}
}
