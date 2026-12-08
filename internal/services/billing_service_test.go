package services

import "testing"

func TestStatusFromStripe(t *testing.T) {
	for stripe, want := range map[string]string{
		"active": "active", "trialing": "active", "past_due": "past_due",
		"canceled": "canceled", "unpaid": "canceled", "incomplete_expired": "canceled",
		"paused": "canceled", "incomplete": "", "something_new": "canceled",
	} {
		if got := StatusFromStripe(stripe); got != want {
			t.Errorf("%s -> %q, want %q", stripe, got, want)
		}
	}
}
