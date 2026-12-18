package domain

import "time"

// PricingNoticeDays is the notification period (Founder Executive Order 021):
// pricing starts this many calendar days after the day a business is
// emailed, and early access does not end before the latest such date.
const PricingNoticeDays = 14

// PricingStartsOn is the calendar date pricing starts for a notice sent at
// sentAt: the date PricingNoticeDays after the day it was sent, where the
// day is the one on the clock in loc (a nil loc means UTC). The result is
// midnight UTC on that date, so it carries no time zone of its own and
// stores as a DATE without shifting.
func PricingStartsOn(sentAt time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	y, m, d := sentAt.In(loc).Date()
	return time.Date(y, m, d+PricingNoticeDays, 0, 0, 0, 0, time.UTC)
}
