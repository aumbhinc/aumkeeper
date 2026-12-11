package domain

import (
	"testing"
	"time"
)

func TestEarlyAccessNeverLocks(t *testing.T) {
	EarlyAccess = true
	defer func() { EarlyAccess = false }()
	now := time.Now()
	for name, s := range map[string]Subscription{
		"expired trial": {Status: SubTrialing, TrialEndsAt: now.Add(-time.Hour)},
		"canceled":      {Status: SubCanceled},
	} {
		if !s.CanWrite(now) {
			t.Errorf("%s: cannot save during early access", name)
		}
	}
	if (Subscription{Status: SubPastDue}).Access(now) != AccessGrace {
		t.Error("a failed card payment must still be flagged")
	}
}
