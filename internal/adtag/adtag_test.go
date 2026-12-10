package adtag

import (
	"strings"
	"testing"
)

func TestNothingWithoutConfig(t *testing.T) {
	t.Setenv("GOOGLE_ADS_TAG_ID", "")
	t.Setenv("GOOGLE_ADS_SIGNUP_LABEL", "abcd1234")
	if Tag() != "" || SignupConversion() != "" {
		t.Fatal("rendered a tag without GOOGLE_ADS_TAG_ID")
	}
}

func TestTag(t *testing.T) {
	t.Setenv("GOOGLE_ADS_TAG_ID", " AW-123456789 ")
	got := string(Tag())
	if !strings.Contains(got, `gtag/js?id=AW-123456789"`) || !strings.Contains(got, `gtag("config","AW-123456789")`) {
		t.Fatalf("Tag() = %s", got)
	}
}

func TestSignupConversion(t *testing.T) {
	t.Setenv("GOOGLE_ADS_TAG_ID", "AW-123456789")
	t.Setenv("GOOGLE_ADS_SIGNUP_LABEL", "")
	if SignupConversion() != "" {
		t.Fatal("conversion rendered without a label")
	}
	t.Setenv("GOOGLE_ADS_SIGNUP_LABEL", "AbC-D_efG12")
	got := string(SignupConversion())
	if !strings.Contains(got, `send_to:"AW-123456789/AbC-D_efG12"`) || !strings.Contains(got, "gtag/js") {
		t.Fatalf("SignupConversion() = %s", got)
	}
}

// Values that could break out of the script are refused, not escaped.
func TestRejectsMalformedValues(t *testing.T) {
	for _, id := range []string{"AW-12", "G-ABC123", `AW-123456789"><script>`, "AW-1234 56789"} {
		t.Setenv("GOOGLE_ADS_TAG_ID", id)
		if Tag() != "" {
			t.Errorf("tag id %q accepted", id)
		}
	}
	t.Setenv("GOOGLE_ADS_TAG_ID", "AW-123456789")
	for _, l := range []string{`x"});alert(1)//`, "a b c d", "abc"} {
		t.Setenv("GOOGLE_ADS_SIGNUP_LABEL", l)
		if SignupConversion() != "" {
			t.Errorf("label %q accepted", l)
		}
	}
}
