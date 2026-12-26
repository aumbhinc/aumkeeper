package rounds

import (
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// The weekly report is announced once a week, without amounts.
func TestSummaryAnnouncesTheWeek(t *testing.T) {
	loc, _ := time.LoadLocation("America/Chicago")
	for _, c := range []struct {
		day  int
		want bool
	}{{26, false}, {27, true}, {28, false}} { // Saturday, Sunday, Monday
		day := time.Date(2026, 12, c.day, 0, 0, 0, 0, loc)
		at := day.Add(9 * time.Hour)
		m := ComposeSummary("Shop", "o@example.com", "https://app.test/", []domain.Round{{Title: "Check", DueAt: at, DoneAt: &at, Status: domain.RoundDone}}, day, day.AddDate(0, 0, 1).UTC())
		if got := strings.Contains(m.Body, "https://app.test/routines/week"); got != c.want {
			t.Errorf("%s: week announced = %v", day.Weekday(), got)
		}
		if strings.Contains(m.Body, "$") {
			t.Error("an amount in the email")
		}
	}
}
