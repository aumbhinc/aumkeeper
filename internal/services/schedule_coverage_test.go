package services

import (
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

func TestCoverageWarnings(t *testing.T) {
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	// Daylight saving starts Sunday March 10, 2030, so this week has a
	// 23-hour day.
	start := time.Date(2030, 3, 4, 0, 0, 0, 0, chicago)
	at := func(day, hour int) time.Time { return time.Date(2030, 3, day, hour, 0, 0, 0, chicago) }
	sh := func(id, staff int, name string, from, to time.Time) domain.Shift {
		return domain.Shift{ID: id, StaffID: staff, StaffName: name, Start: from, End: to}
	}
	staff := []StaffPay{{ID: 1, Name: "Ana", Active: true}, {ID: 2, Name: "Ben", Active: true}, {ID: 3, Name: "Cy", Active: false}}
	shifts := []domain.Shift{
		// Ana's overnight from the previous Sunday runs into Monday morning.
		sh(1, 1, "Ana", time.Date(2030, 3, 3, 22, 0, 0, 0, chicago), at(4, 6)),
		sh(2, 1, "Ana", at(4, 5), at(4, 13)), // overlaps shift 1
		sh(3, 2, "Ben", at(5, 9), at(5, 17)),
		sh(4, 2, "Ben", at(6, 9), at(6, 17)),
		sh(5, 3, "Cy", at(7, 9), at(7, 17)),    // Cy has left
		sh(6, 2, "Ben", at(10, 9), at(10, 17)), // the 23-hour Sunday
	}
	got := coverageWarnings(shifts, staff, start, chicago)
	byKind := map[string][]ScheduleWarning{}
	for _, w := range got {
		byKind[w.Kind] = append(byKind[w.Kind], w)
	}
	if o := byKind[WarnOverlap]; len(o) != 1 || !o[0].Blocking || o[0].ShiftIDs[0] != 1 || o[0].ShiftIDs[1] != 2 ||
		!strings.Contains(o[0].Message, "Sun 10pm–6am") {
		t.Errorf("overlap warnings %+v, want shifts 1 and 2 across midnight", o)
	}
	if i := byKind[WarnInactive]; len(i) != 1 || !i[0].Blocking || !strings.Contains(i[0].Message, "Cy") {
		t.Errorf("inactive warnings %+v, want one for Cy", i)
	}
	var empty []string
	for _, w := range byKind[WarnEmptyDay] {
		if w.Blocking {
			t.Errorf("an empty day can be acknowledged: %+v", w)
		}
		empty = append(empty, w.Key)
	}
	// Thursday the 7th has only Cy's shift; it still counts as covered on
	// the schedule (the inactive warning handles it). Friday and Saturday
	// are empty; the DST Sunday is not.
	want := []string{"empty-day:2030-03-08", "empty-day:2030-03-09"}
	if strings.Join(empty, ",") != strings.Join(want, ",") {
		t.Errorf("empty days %v, want %v", empty, want)
	}

	if len(coverageWarnings(nil, staff, start, chicago)) != 0 {
		t.Error("an empty week has nothing to publish, so no warnings")
	}
}
