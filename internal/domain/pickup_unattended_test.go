package domain

import (
	"testing"
	"time"
)

func TestUnattendedAfterDefaultsOutOfRange(t *testing.T) {
	for _, m := range []int{0, -3, MaxUnattendedMinutes + 1} {
		if got := UnattendedAfter(m); got != DefaultUnattendedMinutes*time.Minute {
			t.Errorf("UnattendedAfter(%d) = %v", m, got)
		}
	}
	if got := UnattendedAfter(30); got != 30*time.Minute {
		t.Errorf("UnattendedAfter(30) = %v", got)
	}
}

func TestUnattendedThresholdFromEnvironment(t *testing.T) {
	t.Setenv("PICKUP_UNATTENDED_MINUTES", "25")
	if got := UnattendedThreshold(); got != 25*time.Minute {
		t.Errorf("got %v", got)
	}
	t.Setenv("PICKUP_UNATTENDED_MINUTES", "soon")
	if got := UnattendedThreshold(); got != DefaultUnattendedMinutes*time.Minute {
		t.Errorf("invalid value should use the default, got %v", got)
	}
}

func TestPickupUnattended(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	th := 10 * time.Minute
	cases := []struct {
		name   string
		placed time.Time
		stage  string
		want   bool
	}{
		{"just placed", now.Add(-time.Minute), "new", false},
		{"exactly at threshold", now.Add(-th), "new", true},
		{"long waiting", now.Add(-time.Hour), "new", true},
		{"accepted stops escalation", now.Add(-time.Hour), "accepted", false},
		{"cancelled", now.Add(-time.Hour), "cancelled", false},
		{"unknown time", time.Time{}, "new", false},
	}
	for _, c := range cases {
		if got := PickupUnattended(c.placed, now, c.stage, th); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
