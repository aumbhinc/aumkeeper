package handlers

import (
	"testing"
	"time"
)

func TestStaleSince(t *testing.T) {
	loc := time.UTC
	today := time.Date(2026, 12, 12, 0, 0, 0, 0, loc)
	cases := map[string]struct {
		onClock bool
		since   time.Time
		want    string
	}{
		"clocked in from yesterday":  {true, time.Date(2026, 12, 11, 22, 0, 0, 0, loc), "Fri, Dec 11"},
		"clocked in this morning":    {true, time.Date(2026, 12, 12, 8, 30, 0, 0, loc), ""},
		"not clocked in":             {false, time.Date(2026, 12, 11, 22, 0, 0, 0, loc), ""},
		"no clock-in time on record": {true, time.Time{}, ""},
	}
	for name, c := range cases {
		if got := staleSince(c.onClock, c.since, today, loc); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}
