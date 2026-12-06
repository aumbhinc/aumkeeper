package config

import (
	"log"
	"os"
	"time"
)

// DefaultTimezone is used when APP_TIMEZONE is not set.
const DefaultTimezone = "America/Chicago"

// Location returns the business timezone used to split work days, from
// APP_TIMEZONE (an IANA name such as "America/New_York"). An invalid value
// falls back to DefaultTimezone.
func Location() *time.Location {
	name := os.Getenv("APP_TIMEZONE")
	if name == "" {
		name = DefaultTimezone
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		log.Printf("⚠️ invalid APP_TIMEZONE %q (%v); using %s", name, err, DefaultTimezone)
		loc, _ = time.LoadLocation(DefaultTimezone)
	}
	return loc
}
