package config

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBusinessDayBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, zone, date, start string
		hours                   time.Duration
	}{
		{"spring forward", "America/Chicago", "2026-03-08", "2026-03-08T06:00:00Z", 23},
		{"fall back", "America/Chicago", "2026-11-01", "2026-11-01T05:00:00Z", 25},
		{"midnight skipped", "America/Sao_Paulo", "2018-11-04", "2018-11-04T03:00:00Z", 23},
		{"date skipped", "Pacific/Apia", "2011-12-30", "2011-12-30T10:00:00Z", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loc, err := ParseBusinessLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			day, err := time.Parse(time.DateOnly, tc.date)
			if err != nil {
				t.Fatal(err)
			}
			start, end := BusinessDayStart(day, loc), BusinessDayStart(day.AddDate(0, 0, 1), loc)
			if start.UTC().Format(time.RFC3339) != tc.start || end.Sub(start) != tc.hours*time.Hour {
				t.Fatalf("boundaries %s to %s, duration %s", start, end, end.Sub(start))
			}
		})
	}
}

func TestWorkspaceLocationValidationAndFallback(t *testing.T) {
	for _, invalid := range []string{"", "Local", "../America/Chicago", "America/Missing", "right/America/Chicago"} {
		if _, err := ParseBusinessLocation(invalid); !errors.Is(err, ErrTimeZone) {
			t.Errorf("%q accepted: %v", invalid, err)
		}
	}
	fallback := time.FixedZone("deployment", 3600)
	if got := BusinessLocation(WithBusinessLocation(context.Background(), ""), fallback); got != fallback {
		t.Fatalf("default location = %v", got)
	}
}
