package services

import (
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

func reviewWeek(t *testing.T) (time.Time, *time.Location) {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	return time.Date(2026, 12, 7, 0, 0, 0, 0, loc), loc // a Monday
}

func at(loc *time.Location, day, hour int) time.Time {
	return time.Date(2026, 12, day, hour, 0, 0, 0, loc)
}

func tptr(t time.Time) *time.Time { return &t }

func findRow(t *testing.T, rv StaffReview, id int) StaffReviewRow {
	t.Helper()
	for _, r := range rv.Rows {
		if r.StaffID == id {
			return r
		}
	}
	t.Fatalf("no row for staff %d", id)
	return StaffReviewRow{}
}

func kinds(rv StaffReview) map[string]int {
	out := map[string]int{}
	for _, e := range rv.Exceptions {
		out[e.Kind]++
	}
	return out
}

func TestStaffReviewHoursAndMissedPunches(t *testing.T) {
	start, loc := reviewWeek(t)
	now := at(loc, 10, 12) // Thursday noon
	staff := []StaffPay{
		{ID: 1, Name: "Ana", Wage: 20, Hourly: true, Active: true},
		{ID: 2, Name: "Ben", Wage: 1000, Hourly: false, Active: true},
		{ID: 3, Name: "Cy", Active: true},
	}
	shifts := []domain.Shift{
		{StaffID: 1, StaffName: "Ana", Start: at(loc, 7, 9), End: at(loc, 7, 17), Published: true},
		{StaffID: 1, StaffName: "Ana", Start: at(loc, 8, 9), End: at(loc, 8, 17), Published: true}, // no punch
		{StaffID: 2, StaffName: "Ben", Start: at(loc, 9, 9), End: at(loc, 9, 13), Published: true},
		{StaffID: 2, StaffName: "Ben", Start: at(loc, 12, 9), End: at(loc, 12, 13), Published: true}, // future
		{StaffID: 3, StaffName: "Cy", Start: at(loc, 11, 9), End: at(loc, 11, 13), Published: false},
	}
	entries := []domain.TimeEntry{
		{ID: 10, StaffID: 1, StaffName: "Ana", ClockIn: at(loc, 7, 9), ClockOut: tptr(at(loc, 7, 17)), Reviewed: true},
		{ID: 11, StaffID: 2, StaffName: "Ben", ClockIn: at(loc, 9, 9), ClockOut: tptr(at(loc, 9, 13))},
		{ID: 12, StaffID: 2, StaffName: "Ben", ClockIn: at(loc, 9, 18)}, // still open 18h later
	}
	rv := BuildStaffReview(StaffReviewInput{Start: start, Loc: loc, Now: now, Staff: staff, Shifts: shifts, Entries: entries})

	if !rv.SchedulePublished || rv.Drafts != 1 {
		t.Fatalf("published=%v drafts=%d", rv.SchedulePublished, rv.Drafts)
	}
	ana := findRow(t, rv, 1)
	if ana.Scheduled != 16*time.Hour || ana.Worked != 8*time.Hour || ana.Approved != 8*time.Hour {
		t.Errorf("Ana scheduled=%v worked=%v approved=%v", ana.Scheduled, ana.Worked, ana.Approved)
	}
	if ana.Cost != 320 {
		t.Errorf("Ana cost = %v, want 320", ana.Cost)
	}
	ben := findRow(t, rv, 2)
	if ben.Cost != 0 {
		t.Errorf("salaried Ben has scheduled cost %v", ben.Cost)
	}
	if ben.Unapproved != 1 || ben.Approved != 0 {
		t.Errorf("Ben unapproved=%d approved=%v", ben.Unapproved, ben.Approved)
	}
	k := kinds(rv)
	if k[ExceptionNoClockIn] != 1 {
		t.Errorf("no-clock-in exceptions = %d, want 1 (Ana Tuesday only; future shifts don't count)", k[ExceptionNoClockIn])
	}
	if k[ExceptionStillClockedIn] != 1 {
		t.Errorf("still-clocked-in exceptions = %d, want 1", k[ExceptionStillClockedIn])
	}
	for _, e := range rv.Exceptions {
		if e.Link == "" {
			t.Errorf("exception %q has no link to its record", e.What)
		}
		if e.Kind == ExceptionStillClockedIn && e.Link != "/timesheet/shifts/12" {
			t.Errorf("open shift links to %q", e.Link)
		}
	}
	cy := findRow(t, rv, 3)
	if !cy.NoActivity() || cy.HasSchedule {
		t.Errorf("Cy has only a draft shift, so should show no activity: %+v", cy)
	}
	if rv.Rows[len(rv.Rows)-1].StaffID != 3 {
		t.Errorf("people with no activity should sort last")
	}
}

func TestStaffReviewMissingDataIsNotZero(t *testing.T) {
	start, loc := reviewWeek(t)
	rv := BuildStaffReview(StaffReviewInput{
		Start: start, Loc: loc, Now: at(loc, 10, 12),
		Staff:  []StaffPay{{ID: 1, Name: "Ana", Active: true}},
		Shifts: []domain.Shift{{StaffID: 1, Start: at(loc, 8, 9), End: at(loc, 8, 17)}}, // draft only
	})
	if rv.SchedulePublished {
		t.Error("a week with only drafts must not count as a published schedule")
	}
	if len(kinds(rv)) != 0 {
		t.Errorf("draft shifts must not create missed clock-ins: %+v", rv.Exceptions)
	}
	if rv.ChecklistsSetUp {
		t.Error("no checklists loaded, so none are set up")
	}
	for d, day := range rv.Days {
		want := ChecklistDayNone
		if d > 3 {
			want = ChecklistDayFuture
		}
		if day.State != want {
			t.Errorf("day %d state = %q, want %q", d, day.State, want)
		}
	}
}

func TestStaffReviewChecklists(t *testing.T) {
	start, loc := reviewWeek(t)
	done := domain.ChecklistItem{Title: "x", Done: true}
	open := domain.ChecklistItem{Title: "y"}
	var lists [7][]domain.Checklist
	lists[0] = []domain.Checklist{{Name: "Opening", Items: []domain.ChecklistItem{done, done}}}
	lists[1] = []domain.Checklist{{Name: "Closing", Items: []domain.ChecklistItem{done, open}}}
	lists[2] = []domain.Checklist{{Name: "Closing", Items: []domain.ChecklistItem{open, open}}}
	lists[3] = []domain.Checklist{{Name: "Closing", Items: []domain.ChecklistItem{open}}} // today
	rv := BuildStaffReview(StaffReviewInput{Start: start, Loc: loc, Now: at(loc, 10, 12), Checklists: lists})

	want := []string{ChecklistDayDone, ChecklistDayPartial, ChecklistDayUntouched, ChecklistDayToday, ChecklistDayFuture}
	for d, w := range want {
		if rv.Days[d].State != w {
			t.Errorf("day %d = %q, want %q", d, rv.Days[d].State, w)
		}
	}
	if n := kinds(rv)[ExceptionChecklist]; n != 2 {
		t.Errorf("checklist exceptions = %d, want 2 (today is still in progress)", n)
	}
	if !strings.Contains(rv.Exceptions[0].What, "1 of 2 done on Tue Dec 8") {
		t.Errorf("first exception = %q", rv.Exceptions[0].What)
	}
}

func TestStaffReviewTasks(t *testing.T) {
	start, loc := reviewWeek(t)
	day := func(d int) *time.Time { v := time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC); return &v }
	tasks := []domain.Task{
		{ID: 1, StaffID: 1, StaffName: "Ana", Title: "Restock", Status: domain.TaskDone, DueDate: day(8), CompletedAt: tptr(at(loc, 8, 15))},
		{ID: 2, StaffID: 1, StaffName: "Ana", Title: "Clean fridge", Status: domain.TaskTodo, DueDate: day(8)},
		{ID: 3, StaffID: 1, StaffName: "Ana", Title: "Order cups", Status: domain.TaskTodo, DueDate: day(12)},
		{ID: 4, StaffID: 1, StaffName: "Ana", Title: "Price labels", Status: domain.TaskSubmitted, DueDate: day(9), SubmittedAt: tptr(at(loc, 9, 16))},
		{ID: 5, StaffID: 1, StaffName: "Ana", Title: "Old one", Status: domain.TaskDone, CompletedAt: tptr(at(loc, 9, 10))},
		{ID: 6, StaffID: 1, StaffName: "Ana", Title: "Called off", Status: domain.TaskCancelled, DueDate: day(8)},
		{ID: 7, StaffID: 0, Title: "Unassigned", Status: domain.TaskTodo, DueDate: day(8)},
		{ID: 8, StaffID: 1, StaffName: "Ana", Title: "Next week", Status: domain.TaskTodo, DueDate: day(15)},
	}
	rv := BuildStaffReview(StaffReviewInput{Start: start, Loc: loc, Now: at(loc, 10, 12), Tasks: tasks})
	ana := findRow(t, rv, 1)
	if ana.TasksDue != 4 || ana.TasksDone != 1 || ana.TasksLate != 1 || ana.DoneOther != 1 {
		t.Errorf("Ana due=%d done=%d late=%d other=%d", ana.TasksDue, ana.TasksDone, ana.TasksLate, ana.DoneOther)
	}
	k := kinds(rv)
	if k[ExceptionTaskLate] != 2 || k[ExceptionTaskWaiting] != 1 {
		t.Errorf("task exceptions = %v", k)
	}
	for _, e := range rv.Exceptions {
		if e.Kind == ExceptionTaskLate && e.Link != "/tasks/2/edit" && e.Link != "/tasks/7/edit" {
			t.Errorf("late task links to %q", e.Link)
		}
	}
}

// Work that is late, or that nobody is there to do, must stay on this week's
// review until it is done. It used to drop off on Monday, or never show.
func TestStaffReviewKeepsWorkNobodyIsDoing(t *testing.T) {
	start, loc := reviewWeek(t)
	day := func(m time.Month, d int) *time.Time { v := time.Date(2026, m, d, 0, 0, 0, 0, time.UTC); return &v }
	in := StaffReviewInput{
		Start: start, Loc: loc, Now: at(loc, 10, 12), // Thursday noon
		Staff: []StaffPay{{ID: 1, Name: "Ana", Active: true}, {ID: 2, Name: "Ben"}},
		Tasks: []domain.Task{
			{ID: 1, StaffID: 1, StaffName: "Ana", Title: "Fix the door", Status: domain.TaskTodo, DueDate: day(12, 4)},
			{ID: 2, Title: "Call the plumber", Status: domain.TaskTodo, DueDate: day(12, 9)},
			{ID: 3, StaffID: 2, StaffName: "Ben", Title: "Order cups", Status: domain.TaskTodo, DueDate: day(12, 20)},
			{ID: 4, StaffID: 1, StaffName: "Ana", Title: "Not due yet", Status: domain.TaskTodo, DueDate: day(12, 20)},
			{ID: 5, Title: "Anyone, later", Status: domain.TaskTodo, DueDate: day(12, 11)},
			{ID: 6, StaffID: 2, StaffName: "Ben", Title: "Done before leaving", Status: domain.TaskDone, DueDate: day(12, 4), CompletedAt: tptr(at(loc, 4, 9))},
		},
	}
	rv := BuildStaffReview(in)
	var got []string
	for _, e := range rv.Exceptions {
		got = append(got, e.Link+" "+e.Who+": "+e.What)
	}
	want := []string{
		"/tasks/1/edit Ana: “Fix the door” was due Fri Dec 4 and isn't done.",
		"/tasks/2/edit : “Call the plumber” was due Wed Dec 9 and isn't done. Nobody has it. Give it to someone.",
		"/tasks/3/edit Ben: “Order cups” still needs doing. They are no longer active, so give it to someone else.",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("to fix:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if ana := findRow(t, rv, 1); ana.Exceptions != 1 || ana.TasksDue != 0 {
		t.Errorf("Ana: %+v; an older late task needs a look but was not due this week", ana)
	}

	// An earlier week's review keeps to its own week.
	in.Start = start.AddDate(0, 0, -7)
	if rv := BuildStaffReview(in); len(rv.Exceptions) != 1 || rv.Exceptions[0].Link != "/tasks/1/edit" {
		t.Errorf("last week's review: %+v, want only the task due then", rv.Exceptions)
	}
}

// While a shift is running the owner can still call someone, so the review
// says who isn't there, not only who never came once the day is over.
func TestStaffReviewShiftsRunningNow(t *testing.T) {
	start, loc := reviewWeek(t)
	shift := func(id, staff int, name string, day, from, to int, published bool) domain.Shift {
		return domain.Shift{ID: id, StaffID: staff, StaffName: name, Start: at(loc, day, from), End: at(loc, day, to), Published: published}
	}
	in := StaffReviewInput{
		Start: start, Loc: loc,
		Staff: []StaffPay{{ID: 1, Name: "Ana", Active: true}, {ID: 2, Name: "Ben", Active: true}, {ID: 3, Name: "Cy", Active: true}, {ID: 4, Name: "Dee"}},
		Shifts: []domain.Shift{
			shift(1, 1, "Ana", 10, 9, 17, true),
			shift(2, 2, "Ben", 10, 9, 17, true),
			shift(3, 3, "Cy", 10, 13, 21, false),
			shift(4, 4, "Dee", 12, 9, 17, true),
			shift(5, 1, "Ana", 11, 9, 17, false), // tomorrow's draft can wait
		},
		Entries: []domain.TimeEntry{{ID: 9, StaffID: 2, StaffName: "Ben", ClockIn: at(loc, 10, 8)}},
	}
	fix := func(now time.Time) string {
		in.Now = now
		var out []string
		for _, e := range BuildStaffReview(in).Exceptions {
			out = append(out, e.Kind+" "+e.Who+" "+e.Link)
		}
		return strings.Join(out, "\n")
	}
	later := "\nshift-hidden Cy /schedule?week=2026-12-07\nshift-nobody Dee /schedule/shifts/4/edit"
	if got := fix(at(loc, 10, 9).Add(14 * time.Minute)); got != later[1:] {
		t.Errorf("14 minutes in:\n%s", got)
	}
	if got := fix(at(loc, 10, 9).Add(15 * time.Minute)); got != "not-in-yet Ana /timeclock?staff=1"+later {
		t.Errorf("15 minutes in:\n%s", got)
	}
	if got := fix(at(loc, 10, 17)); !strings.HasPrefix(got, "no-clock-in Ana /timesheet/shifts/new") {
		t.Errorf("once the shift is over:\n%s", got)
	}
}

// A business can have thousands of old open tasks. They must not bury who is
// missing from work right now, nor make the page endless.
func TestStaffReviewOldTasksDoNotBuryWhoIsMissing(t *testing.T) {
	start, loc := reviewWeek(t)
	in := StaffReviewInput{
		Start: start, Loc: loc, Now: at(loc, 10, 12),
		Staff:  []StaffPay{{ID: 1, Name: "Ana", Active: true}},
		Shifts: []domain.Shift{{ID: 1, StaffID: 1, StaffName: "Ana", Start: at(loc, 10, 9), End: at(loc, 10, 17), Published: true}},
	}
	old := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	add := func(n int) {
		for range n {
			id := len(in.Tasks) + 1
			due := old.AddDate(0, 0, id%100)
			in.Tasks = append(in.Tasks, domain.Task{ID: id, StaffID: 1, StaffName: "Ana", Title: "Old", Status: domain.TaskTodo, DueDate: &due})
		}
	}
	add(maxReviewTasks)
	rv := BuildStaffReview(in)
	if len(rv.Exceptions) != maxReviewTasks+1 || rv.Exceptions[0].Kind != ExceptionNotInYet || kinds(rv)[ExceptionMoreTasks] != 0 {
		t.Fatalf("%d to fix, the first is %q; want Ana's shift, then every late task", len(rv.Exceptions), rv.Exceptions[0].What)
	}
	add(5000)
	rv = BuildStaffReview(in)
	last := rv.Exceptions[len(rv.Exceptions)-1]
	if len(rv.Exceptions) != maxReviewTasks+2 || rv.Exceptions[0].Kind != ExceptionNotInYet ||
		last.What != "5000 more tasks are late or need someone new." || last.Link != "/tasks" {
		t.Errorf("%d to fix, the first is %q, the last is %q", len(rv.Exceptions), rv.Exceptions[0].What, last.What)
	}
	if n := findRow(t, rv, 1).Exceptions; n != maxReviewTasks+5001 {
		t.Errorf("Ana has %d to fix, want every one counted", n)
	}
}

// Late work stays on the list for as long as it takes, so a date from another
// year says which year.
func TestStaffReviewOldTaskSaysItsYear(t *testing.T) {
	start, loc := reviewWeek(t)
	due := time.Date(2025, 12, 9, 0, 0, 0, 0, time.UTC)
	rv := BuildStaffReview(StaffReviewInput{Start: start, Loc: loc, Now: at(loc, 10, 12),
		Tasks: []domain.Task{{ID: 1, Title: "Fix the door", Status: domain.TaskTodo, DueDate: &due}}})
	if len(rv.Exceptions) != 1 || !strings.Contains(rv.Exceptions[0].What, "was due Tue Dec 9, 2025 and") {
		t.Errorf("to fix: %+v", rv.Exceptions)
	}
}

// Someone who worked lunch and went home isn't at work for the evening.
func TestStaffReviewSecondShiftOfTheDay(t *testing.T) {
	start, loc := reviewWeek(t)
	in := StaffReviewInput{
		Start: start, Loc: loc, Now: at(loc, 10, 17),
		Staff: []StaffPay{{ID: 1, Name: "Ana", Active: true}},
		Shifts: []domain.Shift{
			{ID: 1, StaffID: 1, StaffName: "Ana", Start: at(loc, 10, 11), End: at(loc, 10, 15), Published: true},
			{ID: 2, StaffID: 1, StaffName: "Ana", Start: at(loc, 10, 16), End: at(loc, 10, 21), Published: true},
		},
		Entries: []domain.TimeEntry{{ID: 1, StaffID: 1, StaffName: "Ana", ClockIn: at(loc, 10, 11), ClockOut: tptr(at(loc, 10, 15))}},
	}
	if k := kinds(BuildStaffReview(in)); len(k) != 1 || k[ExceptionNotInYet] != 1 {
		t.Errorf("an hour into the evening shift: %v, want Ana not in yet", k)
	}
	// It must not turn into all clear once the evening is over.
	in.Now = at(loc, 11, 9)
	if k := kinds(BuildStaffReview(in)); len(k) != 1 || k[ExceptionNoClockIn] != 1 {
		t.Errorf("the next morning: %v, want the evening Ana missed", k)
	}
	// A punch that was for no other shift still counts, up to two hours early.
	evening := in
	evening.Shifts = in.Shifts[1:]
	if k := kinds(BuildStaffReview(evening)); len(k) != 0 {
		t.Errorf("came early and left before the shift: %v", k)
	}
	in.Now = at(loc, 10, 17)
	// Clocked in early and still there, or here for part of it, is not late.
	in.Entries[0].ClockOut = nil
	if k := kinds(BuildStaffReview(in)); len(k) != 0 {
		t.Errorf("still at work since lunch: %v", k)
	}
	in.Entries[0].ClockOut = tptr(at(loc, 10, 16).Add(5 * time.Minute))
	if k := kinds(BuildStaffReview(in)); len(k) != 0 {
		t.Errorf("came in and left: %v", k)
	}
}
