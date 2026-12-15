package domain

import (
	"os"
	"strconv"
	"time"
)

// An online pickup order nobody has accepted or declined is unattended.
// Staff are alerted again once it has waited past a threshold (#529).
// Acknowledging the order (accept or decline) moves it out of "new",
// which ends the escalation without any further state.

// DefaultUnattendedMinutes is the provisional wait before escalation.
const DefaultUnattendedMinutes = 10

// MaxUnattendedMinutes bounds a configured threshold (one day).
const MaxUnattendedMinutes = 24 * 60

// UnattendedAfter returns the configured threshold, or the default when
// it is unset or out of range.
func UnattendedAfter(minutes int) time.Duration {
	if minutes <= 0 || minutes > MaxUnattendedMinutes {
		minutes = DefaultUnattendedMinutes
	}
	return time.Duration(minutes) * time.Minute
}

// UnattendedThreshold reads PICKUP_UNATTENDED_MINUTES (unset or invalid
// means the default).
func UnattendedThreshold() time.Duration {
	minutes, _ := strconv.Atoi(os.Getenv("PICKUP_UNATTENDED_MINUTES"))
	return UnattendedAfter(minutes)
}

// PickupUnattended reports whether an order placed at placedAt, still
// waiting in the "new" stage, has passed the threshold. A zero placedAt is
// never unattended.
func PickupUnattended(placedAt, now time.Time, stage string, threshold time.Duration) bool {
	if placedAt.IsZero() || stage != "new" {
		return false
	}
	return !now.Before(placedAt.Add(threshold))
}
