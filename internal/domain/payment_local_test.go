package domain

import "testing"

func TestLocalPaymentMethods(t *testing.T) {
	for _, country := range []string{"", "US", "XX"} {
		if got := PaymentMethodsIn(country); len(got) != len(PaymentMethods) || got[3].Label != "Bank transfer (ACH or wire)" {
			t.Errorf("%q: the American list changed: %+v", country, got)
		}
	}
	for country, methods := range localPaymentMethods {
		seen := map[string]bool{}
		for _, m := range methods {
			// An unknown key would be refused by the database.
			if !ValidPaymentMethod(m.Key) || seen[m.Key] || m.Label == "" {
				t.Errorf("%s: bad method %+v", country, m)
			}
			seen[m.Key] = true
		}
		if !seen[PayCash] {
			t.Errorf("%s has no cash", country)
		}
	}
	for _, tc := range [][3]string{
		{"NP", PayBankTransfer, "Bank transfer or QR"}, {"NP", PayZelle, "Zelle"},
		{"US", PayBankTransfer, "Bank transfer (ACH or wire)"}, {"NP", "gone", "gone"},
	} {
		if got := PaymentMethodLabelIn(tc[0], tc[1]); got != tc[2] {
			t.Errorf("%s %s = %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
}
