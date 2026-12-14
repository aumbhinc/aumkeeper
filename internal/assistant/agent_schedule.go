package assistant

import (
	"errors"
	"time"
)

// NextAgentRun returns the next interval boundary strictly after now.
// It coalesces missed intervals rather than replaying a backlog.
// Persistence, leases and idempotency are required before dispatch.
func NextAgentRun(anchor, now time.Time, interval time.Duration) (time.Time, error) {
	if anchor.IsZero() || now.IsZero() || interval < time.Minute || interval > 30*24*time.Hour {
		return time.Time{}, errors.New("assistant: invalid agent schedule")
	}
	anchor, now = anchor.UTC(), now.UTC()
	if anchor.After(now) {
		return anchor, nil
	}
	elapsed := now.Sub(anchor)
	if elapsed == time.Duration(1<<63-1) {
		return time.Time{}, errors.New("assistant: schedule range exceeded")
	}
	return now.Add(interval - elapsed%interval), nil
}
