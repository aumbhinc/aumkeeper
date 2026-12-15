package growth_test

import (
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/growth"
)

func TestPathsCoverIndustryPagesAndAreStoredSafely(t *testing.T) {
	for _, slug := range handlers.IndustrySlugs {
		if !growth.ValidPath("industry-" + slug) {
			t.Errorf("industry page %q is not an entry path", slug)
		}
	}
	for _, p := range growth.Paths() {
		if len(p) > 48 || p != lowerSlug(p) {
			t.Errorf("path %q would break the table check", p)
		}
	}
	for _, bad := range []string{"", "Home", "home?x=1", "/", "unknown", "industry-bakeries"} {
		if growth.ValidPath(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func lowerSlug(s string) string {
	out := []byte{}
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
			out = append(out, c)
		}
	}
	return string(out)
}

func TestSignupEntryAndRate(t *testing.T) {
	if growth.SignupEntry("sale-demo") != "sale-demo" || growth.SignupEntry("junk") != growth.Unknown || growth.SignupEntry("") != growth.Unknown {
		t.Error("signup entry not normalized")
	}
	if growth.Rate(1, 3) != 33 || growth.Rate(1, 0) != 0 {
		t.Error("rate")
	}
	if _, ok := growth.ParseEvent("first_paid_sale"); ok {
		t.Error("activation events must not be accepted from the browser")
	}
}
