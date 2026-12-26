package services

import (
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// A repeated shift keeps its local clock times: overnight shifts still end
// the next morning, and a clock change moves nobody's start (#1738).
func TestRepeatCopyKeepsLocalTimes(t *testing.T) {
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	day := func(m time.Month, d int) time.Time { return calendarDay(2030, m, d) }
	at := func(m time.Month, d, h, min int) time.Time { return time.Date(2030, m, d, h, min, 0, 0, chicago) }

	// Clocks go forward on Sunday March 10, 2030, and back on November 3.
	overnight := domain.Shift{WorkspaceID: 7, StaffID: 3, StaffName: "Cy", Start: at(3, 4, 22, 0), End: at(3, 5, 6, 0), Position: "Overnight", Notes: "Lock the cooler"}
	cp, ok := repeatCopy(overnight, day(3, 4), day(3, 9), chicago) // Saturday night into the short Sunday
	if !ok || !cp.Start.Equal(at(3, 9, 22, 0)) || !cp.End.Equal(at(3, 10, 6, 0)) || cp.Hours() != 7 {
		t.Errorf("overnight into the clock change: %v to %v (%v hours, ok %v), want 10pm to 6am, 7 hours", cp.Start, cp.End, cp.Hours(), ok)
	}
	if cp.StaffID != 3 || cp.Position != "Overnight" || cp.Notes != "Lock the cooler" || cp.ID != 0 || cp.Published {
		t.Errorf("a copy keeps the person, position and note, and is a new draft: %+v", cp)
	}
	// Backwards works too, and so does a half-hour start.
	early := domain.Shift{StaffID: 1, Start: at(3, 12, 5, 30), End: at(3, 12, 13, 30)}
	cp, ok = repeatCopy(early, day(3, 12), day(3, 8), chicago)
	if !ok || !cp.Start.Equal(at(3, 8, 5, 30)) || cp.Hours() != 8 {
		t.Errorf("copy to an earlier day across the clock change: %v (%v hours, ok %v)", cp.Start, cp.Hours(), ok)
	}
	// A 24-hour shift would be 25 hours on the day clocks go back: no shift
	// may be that long, so it is left out instead of failing the repeat.
	allDay := domain.Shift{StaffID: 1, Start: at(10, 28, 6, 0), End: at(10, 29, 6, 0)}
	if _, ok := repeatCopy(allDay, day(10, 28), day(11, 2), chicago); ok {
		t.Error("a copy longer than 24 hours can't be saved and should be left out")
	}
	if cp, ok := repeatCopy(allDay, day(10, 28), day(10, 30), chicago); !ok || cp.Hours() != 24 {
		t.Errorf("a 24-hour shift on an ordinary day: %v hours, ok %v", cp.Hours(), ok)
	}
}

func TestRepeatTargets(t *testing.T) {
	from := calendarDay(2030, 1, 7)
	days, ok := repeatTargets([]string{"2030-01-09", " 2030-01-08 ", "", "2030-01-07", "2030-01-09", "2030-02-01"}, from)
	var got []string
	for _, d := range days {
		got = append(got, d.Format(time.DateOnly))
	}
	if want := "2030-01-08,2030-01-09,2030-02-01"; !ok || strings.Join(got, ",") != want {
		t.Errorf("targets %v (ok %v), want %s: in order, each once, without the day itself or empty boxes", got, ok, want)
	}
	if _, ok := repeatTargets([]string{"2030-01-08", "next friday"}, from); ok {
		t.Error("something that isn't a date should be reported, not ignored")
	}
	if _, ok := repeatTargets([]string{"1800-01-01"}, from); ok {
		t.Error("a date centuries away is a mistake")
	}
}

// Where clocks skip midnight (Chile, September 8, 2030, goes from 23:59
// straight to 01:00) the day still exists and can be repeated onto.
func TestRepeatOntoADayWithoutMidnight(t *testing.T) {
	santiago, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	from := calendarDay(2030, 9, 2)
	days, ok := repeatTargets([]string{"2030-09-08"}, from)
	if !ok || len(days) != 1 || days[0].Format(time.DateOnly) != "2030-09-08" {
		t.Fatalf("targets %v (ok %v), want September 8", days, ok)
	}
	sh := domain.Shift{StaffID: 1, Start: time.Date(2030, 9, 2, 9, 0, 0, 0, santiago), End: time.Date(2030, 9, 2, 17, 0, 0, 0, santiago)}
	cp, ok := repeatCopy(sh, from, days[0], santiago)
	if want := time.Date(2030, 9, 8, 9, 0, 0, 0, santiago); !ok || !cp.Start.Equal(want) || cp.Hours() != 8 {
		t.Errorf("copy onto the day without midnight: %v, %v hours, ok %v; want %v", cp.Start, cp.Hours(), ok, want)
	}
}

// Overtime before publishing (#1738): past 40 hours in the week the owner
// is told, and may publish anyway.
func TestCoverageWarnsAboutOvertime(t *testing.T) {
	loc := time.UTC
	start := time.Date(2030, 1, 7, 0, 0, 0, 0, loc)
	staff := []StaffPay{{ID: 1, Name: "Ana", Active: true, Hourly: true}, {ID: 2, Name: "Ben", Active: true, Hourly: true},
		{ID: 3, Name: "Cy", Active: true}, {ID: 4, Name: "Dee", Active: false, Hourly: true}}
	var shifts []domain.Shift
	id := 0
	add := func(staffID int, name string, day, from int, hours float64) {
		id++
		s := start.AddDate(0, 0, day).Add(time.Duration(from) * time.Hour)
		shifts = append(shifts, domain.Shift{ID: id, StaffID: staffID, StaffName: name, Start: s, End: s.Add(time.Duration(hours * float64(time.Hour)))})
	}
	for day := 0; day < 7; day++ {
		add(1, "Ana", day, 6, 8.25) // 57.75 hours
		add(3, "Cy", day, 14, 8)    // 56 hours, salaried
		add(4, "Dee", day, 14, 8)   // has left: its own warning, not this one
	}
	for day := 0; day < 5; day++ {
		add(2, "Ben", day, 9, 8) // exactly 40: not overtime
	}
	// Ben's overnight from the Sunday before belongs to last week's hours.
	shifts = append(shifts, domain.Shift{ID: 99, StaffID: 2, StaffName: "Ben", Start: start.Add(-3 * time.Hour), End: start.Add(5 * time.Hour)})

	var over []ScheduleWarning
	for _, w := range coverageWarnings(shifts, staff, start, loc) {
		if w.Kind == WarnOvertime {
			over = append(over, w)
		}
	}
	if len(over) != 2 {
		t.Fatalf("overtime warnings %+v, want Ana and Cy only", over)
	}
	if w := over[0]; w.Key != "overtime:1:3465" || w.Blocking || w.Message != "Ana is scheduled 57.75 hours this week, 17.75 over 40. Overtime pay may apply." {
		t.Errorf("Ana's warning: %+v", w)
	}
	if w := over[1]; w.Key != "overtime:3:3360" || w.Blocking || w.Message != "Cy is scheduled 56 hours this week, 16 over 40." {
		t.Errorf("Cy is salaried, so no word about overtime pay: %+v", w)
	}
}
