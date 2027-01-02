package services

import (
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

func rulesWeek(t *testing.T) (loc *time.Location, start time.Time, sh func(id, staff int, name string, day, from, hours int) domain.Shift) {
	t.Helper()
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	start = time.Date(2030, 1, 7, 0, 0, 0, 0, loc) // Monday
	return loc, start, func(id, staff int, name string, day, from, hours int) domain.Shift {
		s := time.Date(2030, 1, 7+day, from, 0, 0, 0, loc)
		return domain.Shift{ID: id, StaffID: staff, StaffName: name, Start: s, End: s.Add(time.Duration(hours) * time.Hour)}
	}
}

func openAll(open, close, people int) (r domain.ScheduleRules) {
	r.Saved = true
	for i := range r.Days {
		r.Days[i] = domain.OpenHours{Open: open, Close: close, People: people}
	}
	return r
}

func warningsOf(ws []ScheduleWarning, kind string) (out []ScheduleWarning) {
	for _, w := range ws {
		if w.Kind == kind {
			out = append(out, w)
		}
	}
	return out
}

// A store open around the clock: the hours nobody works are named, with an
// overnight shift from the week before counted, and a closed day left out.
func TestUncoveredHours(t *testing.T) {
	loc, start, sh := rulesWeek(t)
	staff := []StaffPay{{ID: 1, Name: "Ana", Active: true}, {ID: 2, Name: "Ben", Active: true}}
	var shifts []domain.Shift
	shifts = append(shifts, sh(1, 1, "Ana", -1, 22, 8)) // Sunday night into Monday 6am
	for d := range 6 {
		shifts = append(shifts, sh(10+d, 2, "Ben", d, 6, 16), sh(20+d, 1, "Ana", d, 22, 8))
	}
	rules := openAll(0, 1440, 1)
	rules.Days[6] = domain.OpenHours{Closed: true}
	if got := warningsOf(weekWarnings(shifts, staff, rules, start, loc, start), WarnUncovered); len(got) != 0 {
		t.Fatalf("a covered week: %+v", got)
	}
	// Ben goes home early on Wednesday, and Ana is off Thursday night.
	shifts[1+2*2].End = shifts[1+2*2].End.Add(-4 * time.Hour)
	shifts = append(shifts[:2+3*2], shifts[3+3*2:]...)
	got := warningsOf(weekWarnings(shifts, staff, rules, start, loc, start), WarnUncovered)
	if len(got) != 2 || got[0].Blocking || got[0].Message != "Wednesday, Jan 9: nobody is scheduled 6pm–10pm." ||
		got[1].Message != "Thursday, Jan 10: nobody is scheduled 10pm–Fri 6am." {
		t.Fatalf("gaps: %+v", got)
	}
	// A bigger gap is a different warning.
	key := got[0].Key
	shifts[1+2*2].End = shifts[1+2*2].End.Add(-time.Hour)
	if again := warningsOf(weekWarnings(shifts, staff, rules, start, loc, start), WarnUncovered); again[0].Key == key {
		t.Error("accepting a 4 hour gap accepted a 5 hour one")
	}

	// Two people needed from 9am to 1am.
	two := openAll(9*60, 25*60, 2)
	got = warningsOf(weekWarnings([]domain.Shift{sh(1, 1, "Ana", 0, 9, 16), sh(2, 2, "Ben", 0, 9, 8), sh(3, 1, "Ana", 1, 9, 16)}, staff, two, start, loc, start), WarnUncovered)
	if len(got) != 7 || got[0].Message != "Monday, Jan 7: too few people 5pm–Tue 1am (1 of 2)." || got[1].Message != "Tuesday, Jan 8: too few people 9am–Wed 1am (1 of 2)." {
		t.Fatalf("two needed: %+v", got)
	}
	// Nothing planned yet, or no hours saved: nothing to say about gaps, and
	// without hours the empty days still are.
	if got := weekWarnings(nil, staff, rules, start, loc, start); len(got) != 0 {
		t.Errorf("an empty week: %+v", got)
	}
	plain := weekWarnings(shifts[:3], staff, domain.ScheduleRules{}, start, loc, start)
	if len(warningsOf(plain, WarnUncovered)) != 0 || len(warningsOf(plain, WarnEmptyDay)) == 0 {
		t.Errorf("no hours saved: %+v", plain)
	}
}

// The day the clocks go forward has 23 hours, all of them covered.
func TestUncoveredHoursAcrossDaylightSaving(t *testing.T) {
	loc, _, _ := rulesWeek(t)
	start := time.Date(2030, 3, 4, 0, 0, 0, 0, loc)
	var shifts []domain.Shift
	for d := range 7 {
		for i, h := range []int{0, 12} {
			shifts = append(shifts, domain.Shift{ID: d*2 + i, StaffID: i + 1, Start: time.Date(2030, 3, 4+d, h, 0, 0, 0, loc), End: time.Date(2030, 3, 4+d, h+12, 0, 0, 0, loc)})
		}
	}
	if got := uncoveredWarnings(shifts, openAll(0, 1440, 1), start, loc); len(got) != 0 {
		t.Fatalf("covered: %+v", got)
	}
}

func TestRestLongDayAndNotice(t *testing.T) {
	loc, start, sh := rulesWeek(t)
	staff := []StaffPay{{ID: 1, Name: "Ana", Active: true, Hourly: true}, {ID: 2, Name: "Ben", Active: true}}
	shifts := []domain.Shift{sh(1, 1, "Ana", 0, 14, 8), sh(2, 1, "Ana", 1, 4, 11), sh(3, 2, "Ben", 2, 6, 11), sh(4, 1, "Ana", 3, 6, 4), sh(5, 1, "Ana", 3, 10, 6)}
	rules := openAll(0, 1440, 1)
	rules.RestHours, rules.DailyHours, rules.NoticeDays = 10, 8, 14
	ws := weekWarnings(shifts, staff, rules, start, loc, start.AddDate(0, 0, -3))
	if r := warningsOf(ws, WarnRest); len(r) != 1 || r[0].Message != "Ana has only 6 hours off between Mon 2pm–10pm and Tue 4am–3pm. Your rule is 10 hours." {
		t.Errorf("rest: %+v", r)
	}
	if d := warningsOf(ws, WarnLongDay); len(d) != 1 || d[0].Message != "Ana is scheduled 11 hours on Tue and 10 hours on Thu, over your 8-hour day. Overtime pay may apply." {
		t.Errorf("long day: %+v", d)
	}
	if n := warningsOf(ws, WarnNotice); len(n) != 1 || !strings.Contains(n[0].Message, "14 days ahead. For this week that was Mon, Dec 24.") {
		t.Errorf("notice: %+v", n)
	}
	for i := range shifts {
		shifts[i].Published = true
	}
	if n := warningsOf(weekWarnings(shifts, staff, rules, start, loc, start), WarnNotice); len(n) != 0 {
		t.Errorf("nothing left to publish: %+v", n)
	}
}

// Swan Lake's week: one person at 63 hours, one with none.
func TestSuggestCover(t *testing.T) {
	loc, start, sh := rulesWeek(t)
	staff := []StaffPay{{ID: 1, Name: "Trenice", Active: true, Hourly: true}, {ID: 2, Name: "Lax", Active: true}, {ID: 3, Name: "Gone"}, {ID: 4, Name: "Busy", Active: true}}
	var shifts []domain.Shift
	for d := range 5 {
		shifts = append(shifts, sh(1+d, 1, "Trenice", d, 5, 11), sh(20+d, 4, "Busy", d, 5, 8))
	}
	shifts = append(shifts, sh(6, 1, "Trenice", 6, 5, 8))
	ws := warningsOf(weekWarnings(shifts, staff, domain.ScheduleRules{}, start, loc, start), WarnOvertime)
	want := "Lax has 0 hours and isn't scheduled Mon 5am–4pm. Giving Lax that shift would leave Trenice with 52."
	if len(ws) != 1 || ws[0].Suggestion != want || ws[0].SuggestionShift != 1 {
		t.Fatalf("suggestion: %+v", ws)
	}
	// A shift already started can't be given away.
	if _, id, ok := suggestCover(1, shifts, staff, domain.ScheduleRules{}, start, loc, start.AddDate(0, 0, 2).Add(6*time.Hour)); !ok || id != 4 {
		t.Errorf("from Wednesday 6am: shift %d, %v", id, ok)
	}
	// Lax closes on Sunday night, too close to Monday morning; the rest of
	// the week still works.
	if _, id, ok := suggestCover(1, append(shifts, sh(9, 2, "Lax", -1, 16, 8)), staff, domain.ScheduleRules{}, start, loc, start); !ok || id != 2 {
		t.Errorf("after a late Sunday: shift %d, %v", id, ok)
	}
	// Just over the line, the shortest shift that ends the overtime.
	short := []domain.Shift{sh(1, 1, "Trenice", 0, 8, 12), sh(2, 1, "Trenice", 1, 8, 12), sh(3, 1, "Trenice", 2, 8, 4), sh(4, 1, "Trenice", 3, 8, 6), sh(5, 1, "Trenice", 4, 8, 9)}
	if _, id, ok := suggestCover(1, short, staff, domain.ScheduleRules{}, start, loc, start); !ok || id != 3 {
		t.Errorf("3 hours over: shift %d, %v", id, ok)
	}
	if s, _, ok := suggestCover(1, shifts, staff[:1], domain.ScheduleRules{}, start, loc, start); ok {
		t.Errorf("nobody else on the team, but %q", s)
	}
}

// The week ends at midnight on Sunday, but the night doesn't: Monday's early
// shift covers Sunday's late hours and keeps its person from being
// suggested, without counting toward this week.
func TestWeekBoundary(t *testing.T) {
	loc, start, sh := rulesWeek(t)
	staff := []StaffPay{{ID: 1, Name: "Ana", Active: true, Hourly: true}, {ID: 2, Name: "Ben", Active: true, Hourly: true}}
	var rules domain.ScheduleRules
	rules.Saved, rules.DailyHours = true, 8
	for i := range 6 {
		rules.Days[i].Closed = true
	}
	rules.Days[6] = domain.OpenHours{Open: 20 * 60, Close: 28 * 60, People: 1}
	night := []domain.Shift{sh(1, 1, "Ana", 6, 20, 4)}
	if got := weekWarnings(night, staff, rules, start, loc, start); len(got) != 1 || got[0].Message != "Monday, Jan 14: nobody is scheduled midnight–4am." {
		t.Fatalf("a real gap after midnight: %+v", got)
	}
	if got := weekWarnings(append(night, sh(2, 2, "Ben", 7, 0, 4)), staff, rules, start, loc, start); len(got) != 0 {
		t.Fatalf("Monday's early shift covers it: %+v", got)
	}
	// Next week alone plans nothing for this one.
	if got := weekWarnings([]domain.Shift{sh(2, 2, "Ben", 7, 0, 12)}, staff, rules, start, loc, start); len(got) != 0 {
		t.Errorf("only next week is planned: %+v", got)
	}

	var shifts []domain.Shift
	for d := range 5 {
		shifts = append(shifts, sh(1+d, 1, "Ana", d, 9, 8), sh(10+d, 2, "Ben", d, 9, 4))
	}
	shifts = append(shifts, sh(6, 1, "Ana", 6, 20, 8))
	if _, id, ok := suggestCover(1, shifts, staff, domain.ScheduleRules{}, start, loc, start); !ok || id != 6 {
		t.Fatalf("Ben is free on Sunday night: shift %d, %v", id, ok)
	}
	for _, monday := range []domain.Shift{sh(20, 2, "Ben", 7, 0, 8), sh(20, 2, "Ben", 7, 10, 8)} { // at the same time; 6 hours after
		if s, _, ok := suggestCover(1, append(shifts, monday), staff, domain.ScheduleRules{}, start, loc, start); ok {
			t.Errorf("Ben works Monday %s: %q", monday.Start.In(loc).Format("3pm"), s)
		}
	}
	// Monday's hours are not this week's overtime.
	ws := weekWarnings(append(shifts[:10:10], sh(6, 1, "Ana", 7, 0, 8)), staff, domain.ScheduleRules{}, start, loc, start)
	if o := warningsOf(ws, WarnOvertime); len(o) != 0 {
		t.Errorf("next week counted: %+v", o)
	}
}

// Sunday night against a Monday shift that is already published: too little
// rest is a warning, and being booked twice stops the week. Two shifts of
// next week are next week's business.
func TestSundayNightAgainstMonday(t *testing.T) {
	loc, start, sh := rulesWeek(t)
	staff := []StaffPay{{ID: 1, Name: "Ana", Active: true, Hourly: true}}
	var rules domain.ScheduleRules
	rules.Saved, rules.RestHours = true, 8
	for i := range rules.Days {
		rules.Days[i].Closed = true
	}
	sunday := sh(1, 1, "Ana", 6, 20, 6)
	monday := func(id, from, hours int) domain.Shift {
		s := sh(id, 1, "Ana", 7, from, hours)
		s.Published = true
		return s
	}
	check := func(shifts ...domain.Shift) []ScheduleWarning {
		return weekWarnings(shifts, staff, rules, start, loc, start)
	}
	if got := check(sunday, monday(2, 6, 8)); len(got) != 1 || got[0].Kind != WarnRest || got[0].Blocking || got[0].Message != "Ana has only 4 hours off between Sun 8pm–2am and Mon 6am–2pm. Your rule is 8 hours." {
		t.Errorf("4 hours off: %+v", got)
	}
	if got := check(sunday, monday(2, 1, 8)); len(got) != 1 || got[0].Kind != WarnOverlap || !got[0].Blocking || got[0].Key != "overlap:1-2" {
		t.Errorf("booked twice for an hour: %+v", got)
	}
	if got := check(sunday, monday(2, 10, 8)); len(got) != 0 {
		t.Errorf("8 hours off is enough: %+v", got)
	}
	if got := check(sh(9, 1, "Ana", 2, 9, 8), monday(2, 6, 8), monday(3, 13, 4), monday(4, 20, 2)); len(got) != 0 {
		t.Errorf("both shifts are next week's: %+v", got)
	}
	// An overlap inside the week is still reported once.
	if got := warningsOf(check(sh(5, 1, "Ana", 2, 9, 8), sh(6, 1, "Ana", 2, 12, 8)), WarnOverlap); len(got) != 1 {
		t.Errorf("overlap inside the week: %+v", got)
	}
}

func TestRuleChangesRequireFreshAcknowledgement(t *testing.T) {
	loc, start, sh := rulesWeek(t)
	staff := []StaffPay{{ID: 1, Name: "Ana", Active: true, Hourly: true}}
	shifts := []domain.Shift{sh(1, 1, "Ana", 0, 14, 8), sh(2, 1, "Ana", 1, 4, 11)}
	rules := openAll(0, 1440, 1)
	rules.NoticeDays, rules.RestHours, rules.DailyHours = 7, 8, 8
	before := weekWarnings(shifts, staff, rules, start, loc, start)
	rules.NoticeDays, rules.RestHours, rules.DailyHours = 14, 10, 9
	after := weekWarnings(shifts, staff, rules, start, loc, start)
	for _, kind := range []string{WarnNotice, WarnRest, WarnLongDay} {
		old, fresh := warningsOf(before, kind), warningsOf(after, kind)
		if len(old) != 1 || len(fresh) != 1 || old[0].Key == fresh[0].Key {
			t.Errorf("%s needs a new acknowledgement: %v -> %v", kind, old, fresh)
		}
	}
}

func TestSundayCoverageRequiresActiveStaff(t *testing.T) {
	loc, start, sh := rulesWeek(t)
	staff := []StaffPay{{ID: 1, Active: true}, {ID: 2}}
	rules := openAll(0, 1440, 1)
	for i := range 6 {
		rules.Days[i].Closed = true
	}
	rules.Days[6] = domain.OpenHours{Open: 1200, Close: 1560, People: 1}
	shifts := []domain.Shift{sh(1, 1, "Ana", 6, 20, 4), sh(2, 2, "Ben", 7, 0, 2)}
	shifts[1].Published = true
	for _, active := range []bool{false, true} {
		staff[1].Active = active
		gaps := warningsOf(weekWarnings(shifts, staff, rules, start, loc, start), WarnUncovered)
		if active && len(gaps) != 0 || !active && len(gaps) != 1 {
			t.Errorf("Monday staff active=%t, gaps=%v", active, gaps)
		}
	}
}

func TestDailyLimitUsesShiftStartDate(t *testing.T) {
	loc, start, sh := rulesWeek(t)
	p := StaffPay{ID: 1, Name: "Ana", Active: true, Hourly: true}
	shifts := []domain.Shift{sh(1, 1, "Ana", 0, 22, 8), sh(2, 1, "Ana", 1, 12, 6)}
	if w, ok := longDayWarning(p, shifts, 8, start, loc); ok {
		t.Errorf("expected eight hours Monday and six Tuesday: %v", w)
	}
	if w, ok := longDayWarning(p, shifts, 7, start, loc); !ok || !strings.Contains(w.Message, "8 hours on Mon") {
		t.Errorf("expected Monday warning: %v", w)
	}
}
