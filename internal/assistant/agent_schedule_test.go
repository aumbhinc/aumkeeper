package assistant

import (
	"testing"
	"time"
)

func TestNextAgentRun(t *testing.T) {
	anchor := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		offset time.Duration
		want   time.Duration
	}{
		{-time.Minute, 0},
		{0, time.Hour},
		{time.Minute, time.Hour},
		{time.Hour, 2 * time.Hour},
		{49*time.Hour + time.Minute, 50 * time.Hour},
	} {
		got, err := NextAgentRun(anchor, anchor.Add(tc.offset), time.Hour)
		if err != nil || !got.Equal(anchor.Add(tc.want)) {
			t.Fatalf("offset %v: got %v, %v", tc.offset, got, err)
		}
	}
	for _, interval := range []time.Duration{0, -time.Hour, time.Second, 31 * 24 * time.Hour} {
		if _, err := NextAgentRun(anchor, anchor, interval); err == nil {
			t.Fatal("expected invalid interval rejection")
		}
	}
	if _, err := NextAgentRun(time.Time{}, anchor, time.Hour); err == nil {
		t.Fatal("expected missing anchor rejection")
	}
}
