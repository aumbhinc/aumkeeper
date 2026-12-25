package services

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
)

// The weekly staff review (#430) puts a week's schedule, punches,
// checklists and tasks side by side so a manager can see what to fix and
// whom to coach. It reads existing records and changes nothing.

// Kinds of exception on the weekly review.
const (
	ExceptionStillClockedIn = "still-clocked-in"
	ExceptionNoClockIn      = "no-clock-in"
	ExceptionNotInYet       = "not-in-yet"   // the shift is running
	ExceptionShiftHidden    = "shift-hidden" // today's, never published
	ExceptionShiftNobody    = "shift-nobody" // the person has left
	ExceptionShiftProblem   = "shift-problem"
	ExceptionChecklist      = "checklist"
	ExceptionTaskLate       = "task-late"
	ExceptionTaskLeft       = "task-left" // open, with someone no longer active
	ExceptionTaskWaiting    = "task-waiting"
	ExceptionMoreTasks      = "more-tasks" // late and left tasks past maxReviewTasks
)

// maxReviewTasks is how many late and left tasks the review lists one by
// one. A business can have thousands; the rest are counted in one line.
const maxReviewTasks = 50

// noShowGrace is how far a punch may start before a scheduled shift and
// still count as working it.
const noShowGrace = 2 * time.Hour

// lateGrace is how long after a shift starts someone who hasn't clocked in
// counts as late.
const lateGrace = 15 * time.Minute

// StaffReviewInput is everything the review reads.
type StaffReviewInput struct {
	Start time.Time // Monday 00:00 in Loc
	Loc   *time.Location
	Now   time.Time
	Staff []StaffPay
	// Shifts are the week's scheduled shifts, drafts included.
	Shifts []domain.Shift
	// Overnight are the shifts that began before Start and are still running
	// at Now, drafts included. They belong to the week before, so they count
	// only toward who is missing right now.
	Overnight []domain.Shift
	// Entries are the time-clock shifts overlapping the week, Overnight and
	// a last shift that runs past the week. Hours outside it aren't counted.
	Entries []domain.TimeEntry
	// Checklists holds each day's checklists with that day's ticks. Days
	// after today are not read and stay nil.
	Checklists [7][]domain.Checklist
	// Tasks are unfinished tasks plus those finished since Start.
	Tasks []domain.Task
}

// StaffReview is the weekly review.
type StaffReview struct {
	Start time.Time
	// SchedulePublished is false when no shift this week was published,
	// so scheduled hours are unknown rather than zero.
	SchedulePublished bool
	Drafts            int
	// ChecklistsSetUp is false when the business has no checklists.
	ChecklistsSetUp bool
	Rows            []StaffReviewRow
	Exceptions      []ReviewException
	Days            [7]ChecklistDay

	Scheduled, Worked, Approved time.Duration
	TasksDue, TasksDone         int
	Cost                        float64 // scheduled cost of hourly staff
}

// StaffReviewRow is one person's week.
type StaffReviewRow struct {
	StaffID int
	Name    string
	// Scheduled counts published shifts only.
	Scheduled, Worked, Approved time.Duration
	HasSchedule, HasPunches     bool
	// Unapproved is the number of finished shifts not yet reviewed.
	Unapproved int
	// TasksDue counts tasks due this week that were not cancelled;
	// TasksDone how many of those are done. DoneOther counts tasks
	// finished this week that were due another week or had no due date.
	TasksDue, TasksDone, TasksLate, DoneOther int
	Exceptions                                int
	Cost                                      float64
}

// NoActivity reports a week with nothing scheduled, worked or due.
func (r StaffReviewRow) NoActivity() bool {
	return !r.HasSchedule && !r.HasPunches && r.TasksDue == 0 && r.DoneOther == 0
}

// ReviewException is one thing to look at, linked to its record.
type ReviewException struct {
	Kind    string
	StaffID int // 0 for the whole business (checklists)
	Who     string
	What    string
	When    time.Time
	Link    string
}

// Checklist day states.
const (
	ChecklistDayFuture    = "future"
	ChecklistDayToday     = "today"
	ChecklistDayNone      = "none" // no checklists yet that day
	ChecklistDayDone      = "done"
	ChecklistDayPartial   = "partial"
	ChecklistDayUntouched = "untouched"
)

// ChecklistDay summarizes one day's checklists.
type ChecklistDay struct {
	Date        time.Time // midnight UTC, the business date
	State       string
	Done, Total int // items ticked out of items listed
	Incomplete  []string
}

// BuildStaffReview builds the review from records already loaded.
func BuildStaffReview(in StaffReviewInput) StaffReview {
	loc := in.Loc
	if loc == nil {
		loc = time.UTC
	}
	rv := StaffReview{Start: in.Start}
	week := in.Start.Format(time.DateOnly)
	firstDate := config.BusinessDate(in.Start, loc)
	end := config.BusinessDayStart(firstDate.AddDate(0, 0, 7), loc)
	today := config.BusinessDate(in.Now, loc)
	when := func(t time.Time) string { return t.In(loc).Format("Mon Jan 2, 3:04 PM") }

	rows := map[int]*StaffReviewRow{}
	var order []int
	pay := map[int]StaffPay{}
	row := func(id int, name string) *StaffReviewRow {
		r := rows[id]
		if r == nil {
			r = &StaffReviewRow{StaffID: id, Name: name}
			rows[id] = r
			order = append(order, id)
		}
		if r.Name == "" {
			r.Name = name
		}
		return r
	}
	for _, p := range in.Staff {
		pay[p.ID] = p
		if p.Active {
			row(p.ID, p.Name)
		}
	}
	addExc := func(e ReviewException) {
		rv.Exceptions = append(rv.Exceptions, e)
		if r := rows[e.StaffID]; r != nil {
			r.Exceptions++
		}
	}

	// Schedule: published shifts are what staff were told to work.
	for _, sh := range in.Shifts {
		if !sh.Published {
			rv.Drafts++
			continue
		}
		rv.SchedulePublished = true
		r := row(sh.StaffID, sh.StaffName)
		r.HasSchedule = true
		r.Scheduled += sh.End.Sub(sh.Start)
		if p, ok := pay[sh.StaffID]; ok && p.Hourly {
			r.Cost += sh.Hours() * p.Wage
		}
	}

	// Punches: hours inside the week, approved once reviewed.
	issues := ShiftIssues(in.Entries, in.Now)
	for _, e := range in.Entries {
		stop := in.Now
		if e.ClockOut != nil {
			stop = *e.ClockOut
		}
		from, to := maxTime(e.ClockIn, in.Start), minTime(stop, end)
		if !to.After(from) {
			continue
		}
		r := row(e.StaffID, e.StaffName)
		r.HasPunches = true
		r.Worked += to.Sub(from)
		if e.Reviewed && !e.Open() {
			r.Approved += to.Sub(from)
		} else if !e.Open() {
			r.Unapproved++
		}
		link := fmt.Sprintf("/timesheet/shifts/%d", e.ID)
		for _, is := range issues[e.ID] {
			kind := ExceptionShiftProblem
			if is == IssueStillOpen {
				kind = ExceptionStillClockedIn
				is = "Still clocked in since " + when(e.ClockIn) + ". Add the clock-out time."
			}
			addExc(ReviewException{Kind: kind, StaffID: e.StaffID, Who: r.Name, What: is, When: e.ClockIn, Link: link})
		}
	}

	forAnother := func(sh domain.Shift, from, to time.Time) bool {
		for _, o := range in.Shifts {
			if o.Published && o.StaffID == sh.StaffID && !o.Start.Equal(sh.Start) && from.Before(o.End) && to.After(o.Start) {
				return true
			}
		}
		return false
	}

	// A published shift with no punch near it is a missed clock-in or a
	// no-show; either way the manager should ask, and while the shift is
	// running they can still do something about it. So can they about
	// today's shift its person was never shown, or one whose person left.
	for _, sh := range append(in.Overnight[:len(in.Overnight):len(in.Overnight)], in.Shifts...) {
		running := sh.End.After(in.Now)
		hours := when(sh.Start) + " – " + sh.End.In(loc).Format("3:04 PM")
		if p, known := pay[sh.StaffID]; known && !p.Active && running {
			addExc(ReviewException{
				Kind: ExceptionShiftNobody, StaffID: sh.StaffID, Who: p.Name, When: sh.Start,
				What: "Scheduled " + hours + " but no longer active. Give the shift to someone else.",
				Link: fmt.Sprintf("/schedule/shifts/%d/edit", sh.ID),
			})
			continue
		}
		if !sh.Published {
			if running && !config.BusinessDate(sh.Start, loc).After(today) {
				addExc(ReviewException{
					Kind: ExceptionShiftHidden, StaffID: sh.StaffID, Who: sh.StaffName, When: sh.Start,
					What: "Scheduled " + hours + ", but the shift isn't published, so they can't see it.",
					Link: "/schedule?week=" + WeekStart(sh.Start, loc).Format(time.DateOnly),
				})
			}
			continue
		}
		if running && in.Now.Before(sh.Start.Add(lateGrace)) {
			continue
		}
		// While the shift is running, someone who clocked out before it
		// started isn't there, even if they worked just before it.
		from := sh.Start
		if !running {
			from = from.Add(-noShowGrace)
		}
		worked := false
		for _, e := range in.Entries {
			stop := in.Now
			if e.ClockOut != nil {
				stop = *e.ClockOut
			}
			if e.StaffID == sh.StaffID && e.ClockIn.Before(sh.End) && stop.After(from) {
				// Time that ended before this shift began and was for another
				// one, like lunch before the evening, isn't this shift's.
				if !stop.After(sh.Start) && forAnother(sh, e.ClockIn, stop) {
					continue
				}
				worked = true
				break
			}
		}
		if !worked && running {
			addExc(ReviewException{
				Kind: ExceptionNotInYet, StaffID: sh.StaffID, Who: row(sh.StaffID, sh.StaffName).Name, When: sh.Start,
				What: "Scheduled " + hours + " and hasn't clocked in yet.",
				Link: fmt.Sprintf("/timeclock?staff=%d", sh.StaffID),
			})
		} else if !worked {
			addExc(ReviewException{
				Kind: ExceptionNoClockIn, StaffID: sh.StaffID, Who: rows[sh.StaffID].Name,
				What: "Scheduled " + hours + " but never clocked in. Add the shift if they worked it.",
				When: sh.Start, Link: "/timesheet/shifts/new?week=" + week,
			})
		}
	}

	// Checklists: past days must be finished; today is still in progress.
	for _, lists := range in.Checklists {
		if len(lists) > 0 {
			rv.ChecklistsSetUp = true
		}
	}
	for d := range rv.Days {
		date := firstDate.AddDate(0, 0, d)
		day := ChecklistDay{Date: date}
		switch {
		case date.After(today):
			day.State = ChecklistDayFuture
		case !rv.ChecklistsSetUp:
			day.State = ChecklistDayNone
		default:
			for _, c := range in.Checklists[d] {
				// Nobody could tick a list before it was made. The day it was
				// made counts only if someone started it.
				if date.Before(today) && !c.AddedAt.IsZero() && c.DoneCount() == 0 && !config.BusinessDate(c.AddedAt, loc).Before(date) {
					continue
				}
				day.Total += len(c.Items)
				day.Done += c.DoneCount()
				if !c.Complete() && len(c.Items) > 0 {
					day.Incomplete = append(day.Incomplete, c.Name)
					if date.Before(today) {
						addExc(ReviewException{
							Kind: ExceptionChecklist,
							What: fmt.Sprintf("%s checklist: %d of %d done on %s.", c.Name, c.DoneCount(), len(c.Items), date.Format("Mon Jan 2")),
							When: config.BusinessDayStart(date, loc), Link: "/checklists",
						})
					}
				}
			}
			switch {
			case date.Equal(today):
				day.State = ChecklistDayToday
			case day.Total == 0:
				day.State = ChecklistDayNone
			case day.Done == day.Total:
				day.State = ChecklistDayDone
			case day.Done == 0:
				day.State = ChecklistDayUntouched
			default:
				day.State = ChecklistDayPartial
			}
		}
		rv.Days[d] = day
	}

	// Tasks due this week or finished this week. This week's review also
	// carries open work from outside the week that would otherwise be out of
	// sight: what is still late, and what is left with someone who has gone.
	lastDate := firstDate.AddDate(0, 0, 6)
	thisWeek := !today.Before(firstDate) && !today.After(lastDate)
	for _, t := range in.Tasks {
		if t.Status == domain.TaskCancelled {
			continue
		}
		dueThisWeek := t.DueDate != nil && !t.DueDate.Before(firstDate) && !t.DueDate.After(lastDate)
		doneThisWeek := t.Status == domain.TaskDone && t.CompletedAt != nil &&
			!t.CompletedAt.Before(in.Start) && t.CompletedAt.Before(end)
		waiting := t.Waiting()
		late := t.Overdue(today) && (dueThisWeek || thisWeek)
		p, known := pay[t.StaffID]
		left := known && !p.Active && t.Open() && thisWeek
		if !dueThisWeek && !doneThisWeek && !waiting && !late && !left {
			continue
		}
		link := fmt.Sprintf("/tasks/%d/edit", t.ID)
		who := t.StaffName
		if t.StaffID != 0 {
			r := row(t.StaffID, t.StaffName)
			who = r.Name
			switch {
			case dueThisWeek:
				r.TasksDue++
				if t.Status == domain.TaskDone {
					r.TasksDone++
				} else if late {
					r.TasksLate++
				}
			case doneThisWeek:
				r.DoneOther++
			}
		}
		if late || left {
			e := ReviewException{Kind: ExceptionTaskLate, StaffID: t.StaffID, Who: who, When: in.Now, Link: link}
			if late {
				due := "Mon Jan 2"
				if t.DueDate.Year() != today.Year() {
					due = "Mon Jan 2, 2006"
				}
				e.What = "“" + t.Title + "” was due " + t.DueDate.Format(due) + " and isn't done."
				e.When = config.BusinessDayStart(*t.DueDate, loc)
			} else {
				e.Kind, e.What = ExceptionTaskLeft, "“"+t.Title+"” still needs doing."
			}
			switch {
			case t.StaffID == 0:
				e.What += " Nobody has it. Give it to someone."
			case left:
				e.What += " They are no longer active, so give it to someone else."
			}
			addExc(e)
		}
		if waiting {
			at := in.Now
			if t.SubmittedAt != nil {
				at = *t.SubmittedAt
			}
			addExc(ReviewException{
				Kind: ExceptionTaskWaiting, StaffID: t.StaffID, Who: who,
				What: "“" + t.Title + "” is marked done and waiting for you to check it.",
				// Work waiting for a check can't be edited; this list has the
				// Approve and Send back buttons.
				When: at, Link: fmt.Sprintf("/tasks?focus=check#task-%d", t.ID),
			})
		}
	}

	for _, id := range order {
		r := rows[id]
		rv.Scheduled += r.Scheduled
		rv.Worked += r.Worked
		rv.Approved += r.Approved
		rv.TasksDue += r.TasksDue
		rv.TasksDone += r.TasksDone
		rv.Cost += r.Cost
		rv.Rows = append(rv.Rows, *r)
	}
	// People with something to look at first, then by name.
	sort.SliceStable(rv.Rows, func(i, j int) bool {
		a, b := rv.Rows[i], rv.Rows[j]
		if (a.Exceptions > 0) != (b.Exceptions > 0) {
			return a.Exceptions > 0
		}
		if a.NoActivity() != b.NoActivity() {
			return !a.NoActivity()
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	// Whoever is missing from work right now comes first, and work left undone
	// comes last: it can go back years and would bury them.
	place := func(e ReviewException) int {
		switch e.Kind {
		case ExceptionNotInYet:
			return 0
		case ExceptionTaskLate, ExceptionTaskLeft:
			return 2
		}
		return 1
	}
	sort.SliceStable(rv.Exceptions, func(i, j int) bool {
		a, b := rv.Exceptions[i], rv.Exceptions[j]
		if pa, pb := place(a), place(b); pa != pb {
			return pa < pb
		}
		return a.When.Before(b.When)
	})
	first := sort.Search(len(rv.Exceptions), func(i int) bool { return place(rv.Exceptions[i]) == 2 })
	if more := len(rv.Exceptions) - first - maxReviewTasks; more > 0 {
		what := fmt.Sprintf("%d more tasks are late or need someone new.", more)
		if more == 1 {
			what = "1 more task is late or needs someone new."
		}
		rv.Exceptions = append(rv.Exceptions[:first+maxReviewTasks:first+maxReviewTasks],
			ReviewException{Kind: ExceptionMoreTasks, What: what, When: in.Now, Link: "/tasks"})
	}
	return rv
}

// ForDay returns the active checklists with the ticks of a past business
// day (midnight UTC), for the weekly review.
func (s *ChecklistService) ForDay(ctx context.Context, workspaceID int, day time.Time) ([]domain.Checklist, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.ForDay(ctx, workspaceID, day)
}
