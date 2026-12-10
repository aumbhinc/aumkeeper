package config

import (
	"log"
	"os"
	"strings"
	"time"
)

// LaunchFreeUntil reads the free launch special's last day from
// LAUNCH_FREE_UNTIL, a date such as "2027-03-31". The special lasts through
// that whole day in the business timezone (loc), so it returns the start of
// the next day. Unset or invalid returns the zero time: no special.
func LaunchFreeUntil(loc *time.Location) time.Time {
	return parseLaunchFreeUntil(os.Getenv("LAUNCH_FREE_UNTIL"), loc)
}

func parseLaunchFreeUntil(v string, loc *time.Location) time.Time {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}
	}
	day, err := time.ParseInLocation("2006-01-02", v, loc)
	if err != nil {
		log.Printf("⚠️ invalid LAUNCH_FREE_UNTIL %q (want YYYY-MM-DD): no launch special", v)
		return time.Time{}
	}
	return day.AddDate(0, 0, 1)
}
