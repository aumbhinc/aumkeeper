package lifecycle

import (
	"strings"
	"testing"
	"time"
)

func TestComposePricingNotice(t *testing.T) {
	n := PricingNotice{To: "owner@example.com", BusinessName: "Rivera Coffee", StartsOn: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
	m := ComposePricingNotice(n, "help@example.com")
	if m.To != "owner@example.com" || m.ReplyTo != "help@example.com" {
		t.Fatalf("to %q, reply-to %q", m.To, m.ReplyTo)
	}
	if m.Subject != "AumKeeper pricing starts on Friday, January 1, 2027" {
		t.Errorf("subject %q", m.Subject)
	}
	for _, want := range []string{
		"Rivera Coffee has used AumKeeper free during early access",
		"We said we would email you before any pricing starts",
		"Pricing starts on Friday, January 1, 2027",
		"Free stays $0, with no time limit",
		"Nothing locks",
		"Intelligent is $69 a month",
		"Nobody is charged unless they choose a plan",
		"nothing is billed automatically",
		"Rivera Coffee moves to Free on Friday, January 1, 2027",
		"opens Billing in AumKeeper",
		"Payment is taken in person",
		"Reply to this email or write to help@example.com",
	} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("body missing %q\n%s", want, m.Body)
		}
	}
	for _, banned := range []string{"Specialist", "$690", "complimentary", "free month"} {
		if strings.Contains(m.Subject+m.Body, banned) {
			t.Errorf("notice must not mention %q", banned)
		}
	}
}

func TestComposePricingNoticeDefaults(t *testing.T) {
	m := ComposePricingNotice(PricingNotice{To: "a@example.com", StartsOn: time.Date(2027, 2, 9, 0, 0, 0, 0, time.UTC)}, " ")
	if m.ReplyTo != "" || !strings.Contains(m.Body, "Write to "+DefaultSupportEmail) {
		t.Errorf("no configured support address: reply-to %q\n%s", m.ReplyTo, m.Body)
	}
	if !strings.Contains(m.Body, "Your business has used AumKeeper free") || m.Subject != "AumKeeper pricing starts on Tuesday, February 9, 2027" {
		t.Errorf("%q\n%s", m.Subject, m.Body)
	}
}
