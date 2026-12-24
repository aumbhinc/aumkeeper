package domain

import (
	"strings"
	"testing"
)

// The sign-in email goes to every new sign-up, so it must say what the site
// says (#731): free early access while it lasts, the canonical offer after,
// and never an old "free month" or "trial".
func TestSignInEmailNewLine(t *testing.T) {
	defer func(v bool) { EarlyAccess = v }(EarlyAccess)

	EarlyAccess = true
	on := SignInEmailNewLine()
	if !strings.Contains(on, "Free during early access") {
		t.Errorf("early access on: %q does not say free early access", on)
	}
	if strings.Contains(on, OfferIncluded) {
		t.Errorf("early access on: %q promises the included month", on)
	}

	EarlyAccess = false
	off := SignInEmailNewLine()
	for _, want := range []string{OfferFree, OfferIncluded, "no credit card required"} {
		if !strings.Contains(off, want) {
			t.Errorf("early access off: %q is missing %q", off, want)
		}
	}
	if strings.Contains(off, "early access") {
		t.Errorf("early access off: %q still mentions early access", off)
	}

	for _, line := range []string{on, off} {
		low := strings.ToLower(line)
		for _, gone := range []string{"free month", "trial", "$169", "first year"} {
			if strings.Contains(low, gone) {
				t.Errorf("%q still says %q", line, gone)
			}
		}
	}
}

func TestDocumentFooterButtonIsTrueInBothModes(t *testing.T) {
	if strings.Contains(strings.ToLower(DocumentFooterButton), "trial") {
		t.Errorf("footer button %q promises a trial", DocumentFooterButton)
	}
}

// docs/commercial-playbook.md: Specialist's price shown to customers says
// per week per location, never per month (#1299). Every sentence that
// states it, and the rate wherever it appears in them, carries "per location".
func TestSpecialistPriceSaysPerWeekPerLocation(t *testing.T) {
	defer func(v bool) { EarlyAccess = v }(EarlyAccess)
	EarlyAccess = false
	p, ok := PlanByKey(PlanSpecialist)
	if !ok || !p.PerLocation || p.Rate.Interval != BillingWeek {
		t.Fatalf("Specialist plan %+v: want a weekly per-location plan", p)
	}
	rate := rateLabel(p.Rate, "") // "$690/week"
	for name, text := range map[string]string{
		"SpecialistPrice": SpecialistPrice(),
		"OfferSpecialist": OfferSpecialist(),
		"OfferCopy":       OfferCopy(),
		"OfferCopyNote":   OfferCopyNote(),
		"PublicPlanPrice": PublicPlanPrice(p),
	} {
		if !strings.Contains(text, rate) {
			t.Errorf("%s = %q does not state Specialist's weekly price %q", name, text, rate)
		}
		if strings.Count(text, rate) != strings.Count(text, rate+" per location") {
			t.Errorf("%s = %q states %q without \"per location\"", name, text, rate)
		}
		if strings.Contains(strings.ToLower(text), "690/month") {
			t.Errorf("%s = %q states Specialist per month", name, text)
		}
	}
	if got, want := SpecialistPrice(), "$690/week per location"; got != want {
		t.Errorf("SpecialistPrice() = %q, want %q", got, want)
	}
}
