package repository

import (
	"testing"
	"time"
)

// The start must lie after the deploy, or a shop already online by then could
// be given a later time as its first (#1671).
func TestTrackingStartsAfterAnyLikelyDeploy(t *testing.T) {
	if want := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC); !wentOnlineTrackedFrom.Equal(want) {
		t.Errorf("tracked from %v, want %v", wentOnlineTrackedFrom, want)
	}
}
