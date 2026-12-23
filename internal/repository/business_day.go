package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/config"
)

// businessDay is the calendar date of instant (zero means now) in the
// business's time zone, or the app's default when it has none, as
// midnight UTC (config.BusinessDate). It reads the zone itself, for
// callers that have no signed-in session or were given no date.
func businessDay(ctx context.Context, q StorefrontQueryer, ws int, instant time.Time) (time.Time, error) {
	if instant.IsZero() {
		instant = time.Now()
	}
	var zone string
	if err := q.QueryRow(ctx, `SELECT time_zone FROM workspaces WHERE id = $1`, ws).Scan(&zone); err != nil {
		return time.Time{}, fmt.Errorf("read time zone: %w", err)
	}
	loc := config.BusinessLocation(config.WithBusinessLocation(ctx, zone), config.Location())
	return config.BusinessDate(instant, loc), nil
}

// openBillsAsOf is the date to read what is still owed on: the business's
// today, or the UTC day when that is later, so that bills and payments
// stored with a UTC date (#1313) are not left out for the evening.
func openBillsAsOf(ctx context.Context, q StorefrontQueryer, ws int) (time.Time, error) {
	now := time.Now()
	day, err := businessDay(ctx, q, ws, now)
	if err != nil {
		return time.Time{}, err
	}
	if utc := config.BusinessDate(now, time.UTC); utc.After(day) {
		return utc, nil
	}
	return day, nil
}
