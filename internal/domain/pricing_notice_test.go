package domain

import (
	"testing"
	"time"
)

func TestPricingStartsOn(t *testing.T) {
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Skip("no time zone data")
	}
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name string
		sent time.Time
		loc  *time.Location
		want time.Time
	}{
		{"midday", time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC), time.UTC, day(2027, 1, 1)},
		{"nil location is UTC", time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC), nil, day(2027, 1, 1)},
		{"late evening stays on its own day", time.Date(2026, 12, 18, 23, 59, 0, 0, time.UTC), time.UTC, day(2027, 1, 1)},
		// 02:30 UTC on the 19th is still the evening of the 18th in Chicago.
		{"same moment, earlier day elsewhere", time.Date(2026, 12, 19, 2, 30, 0, 0, time.UTC), chicago, day(2027, 1, 1)},
		{"same moment in UTC", time.Date(2026, 12, 19, 2, 30, 0, 0, time.UTC), time.UTC, day(2027, 1, 2)},
		{"crosses a month end", time.Date(2026, 2, 20, 9, 0, 0, 0, time.UTC), time.UTC, day(2026, 3, 6)},
	} {
		if got := PricingStartsOn(tc.sent, tc.loc); !got.Equal(tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got.Format(time.DateOnly), tc.want.Format(time.DateOnly))
		}
	}
	if PricingNoticeDays != 14 {
		t.Fatal("the notification period is 14 days")
	}
}
