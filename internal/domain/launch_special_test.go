package domain

import (
	"testing"
	"time"
)

func TestTrialEndFor(t *testing.T) {
	saved := LaunchFreeUntil
	t.Cleanup(func() { LaunchFreeUntil = saved })
	day := 24 * time.Hour
	until := time.Date(2027, 4, 1, 5, 0, 0, 0, time.UTC)

	LaunchFreeUntil = time.Time{}
	created := until.Add(-60 * day)
	if got := TrialEndFor(created); !got.Equal(created.Add(TrialLength)) {
		t.Errorf("no special: got %v, want the normal trial", got)
	}
	if LaunchSpecialActive(created) {
		t.Error("no special must never be active")
	}

	LaunchFreeUntil = until
	for _, tc := range []struct {
		name    string
		created time.Time
		want    time.Time
	}{
		{"joins early: free until the date", until.Add(-60 * day), until},
		{"joins days before the end: still gets a full trial", until.Add(-3 * day), until.Add(-3 * day).Add(TrialLength)},
		{"joins after the special: normal trial", until.Add(day), until.Add(day).Add(TrialLength)},
	} {
		if got := TrialEndFor(tc.created); !got.Equal(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	if !LaunchSpecialActive(until.Add(-time.Second)) || LaunchSpecialActive(until) {
		t.Error("special must be active up to, not at, LaunchFreeUntil")
	}
}
