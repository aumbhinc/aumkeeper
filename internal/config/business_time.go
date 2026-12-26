package config

import (
	"context"
	"errors"
	"strings"
	"time"
	_ "time/tzdata"
)

type businessLocationKey struct{}

var ErrTimeZone = errors.New("enter an IANA time zone such as America/Chicago or UTC")

// ParseBusinessLocation accepts named IANA time zones and UTC. Local would
// depend on where the application runs, so it is never a workspace setting.
func ParseBusinessLocation(name string) (*time.Location, error) {
	if name != "UTC" && (!strings.Contains(name, "/") || strings.HasPrefix(name, "posix/") ||
		strings.HasPrefix(name, "right/") || len(name) > 100) {
		return nil, ErrTimeZone
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, ErrTimeZone
	}
	return loc, nil
}

func WithBusinessLocation(ctx context.Context, name string) context.Context {
	loc, _ := ParseBusinessLocation(name)
	return context.WithValue(ctx, businessLocationKey{}, loc)
}

type businessCountryKey struct{}

// WithBusinessCountry carries the signed-in business's country, an ISO code,
// so forms can check addresses and phone numbers by its rules (#1341).
func WithBusinessCountry(ctx context.Context, code string) context.Context {
	return context.WithValue(ctx, businessCountryKey{}, code)
}

// BusinessCountry is that country, or "" when there is no signed-in
// business; currency.LocalFor reads "" as the default country.
func BusinessCountry(ctx context.Context) string {
	code, _ := ctx.Value(businessCountryKey{}).(string)
	return code
}

func BusinessLocation(ctx context.Context, fallback *time.Location) *time.Location {
	if loc, _ := ctx.Value(businessLocationKey{}).(*time.Location); loc != nil {
		return loc
	}
	if fallback != nil {
		return fallback
	}
	return time.UTC
}

// BusinessDate uses UTC midnight as a carrier for a local calendar date.
// It can be passed to a SQL DATE column without converting it again.
func BusinessDate(instant time.Time, loc *time.Location) time.Time {
	y, m, d := instant.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// BusinessDayStart returns the earliest instant of the civil date in loc.
// An offset change at midnight can skip or repeat midnight. Walking the
// offset periods handles both cases and skips a wholly omitted date.
func BusinessDayStart(date time.Time, loc *time.Location) time.Time {
	y, m, d := date.Date()
	civil := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	cursor := civil.Add(-36 * time.Hour)
	for {
		local := cursor.In(loc)
		_, offset := local.Zone()
		_, end := local.ZoneBounds()
		candidate := civil.Add(-time.Duration(offset) * time.Second)
		if candidate.Before(cursor) {
			candidate = cursor
		}
		if end.IsZero() || candidate.Before(end) {
			return candidate.In(loc)
		}
		cursor = end
	}
}
