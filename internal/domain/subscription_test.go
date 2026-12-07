package domain

import (
	"testing"
	"time"
)

func TestSubscriptionAccess(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		sub  Subscription
		want Access
		days int
	}{
		{"trial with days left", Subscription{Status: SubTrialing, TrialEndsAt: now.Add(9*24*time.Hour + time.Hour)}, AccessFull, 10},
		{"trial last hour", Subscription{Status: SubTrialing, TrialEndsAt: now.Add(time.Hour)}, AccessFull, 1},
		{"trial ends now", Subscription{Status: SubTrialing, TrialEndsAt: now}, AccessReadOnly, 0},
		{"trial over", Subscription{Status: SubTrialing, TrialEndsAt: now.Add(-time.Hour)}, AccessReadOnly, 0},
		{"active", Subscription{Status: SubActive}, AccessFull, 0},
		{"past due", Subscription{Status: SubPastDue}, AccessGrace, 0},
		{"canceled", Subscription{Status: SubCanceled}, AccessReadOnly, 0},
		{"unknown status", Subscription{Status: "free_forever"}, AccessReadOnly, 0},
		{"empty", Subscription{}, AccessReadOnly, 0},
	}
	for _, c := range cases {
		if got := c.sub.Access(now); got != c.want {
			t.Errorf("%s: access %d, want %d", c.name, got, c.want)
		}
		if got := c.sub.CanWrite(now); got != (c.want != AccessReadOnly) {
			t.Errorf("%s: CanWrite %v", c.name, got)
		}
		if got := c.sub.TrialDaysLeft(now); got != c.days {
			t.Errorf("%s: days left %d, want %d", c.name, got, c.days)
		}
	}
}
