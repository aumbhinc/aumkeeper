package domain

import "time"

// How often a task repeats. TaskRepeatNone ("") is a one-off task.
const (
	TaskRepeatNone     = ""
	TaskRepeatDaily    = "daily"
	TaskRepeatWeekdays = "weekdays"
	TaskRepeatWeekly   = "weekly"
	TaskRepeatMonthly  = "monthly"
)

// TaskRepeats lists the repeat choices in form order.
var TaskRepeats = []string{TaskRepeatNone, TaskRepeatDaily, TaskRepeatWeekdays, TaskRepeatWeekly, TaskRepeatMonthly}

// ValidTaskRepeat reports whether r is a known repeat choice.
func ValidTaskRepeat(r string) bool {
	for _, v := range TaskRepeats {
		if v == r {
			return true
		}
	}
	return false
}

// TaskRepeatLabel is the short label shown on a task, like "Repeats weekly".
func TaskRepeatLabel(r string) string {
	switch r {
	case TaskRepeatDaily:
		return "Repeats daily"
	case TaskRepeatWeekdays:
		return "Repeats on weekdays"
	case TaskRepeatWeekly:
		return "Repeats weekly"
	case TaskRepeatMonthly:
		return "Repeats monthly"
	}
	return ""
}

// NextTaskDue returns the due date of the next occurrence of a repeating
// task. It steps from the finished task's due date (or today if it had
// none), keeping the weekday or day of month, and keeps stepping until the
// date is today or later, so a task finished late is not born overdue.
// repeatDay is the finished task's Task.RepeatDay. The second result is the
// next task's RepeatDay: the day a monthly task counts from, else 0.
// Dates are calendar days at midnight UTC, as Task.DueDate is.
func NextTaskDue(due *time.Time, repeat string, repeatDay int, today time.Time) (time.Time, int, bool) {
	if !ValidTaskRepeat(repeat) || repeat == TaskRepeatNone {
		return time.Time{}, 0, false
	}
	today = time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	from := today
	if due != nil {
		from = time.Date(due.Year(), due.Month(), due.Day(), 0, 0, 0, 0, time.UTC)
	}
	// Monthly steps count from the original day, so Jan 31 gives Feb 28
	// then Mar 31 rather than drifting to the 28th. A stored day counts only
	// while it explains the due date: a date moved without it wins.
	day := 0
	if repeat == TaskRepeatMonthly {
		day = from.Day()
		if due != nil && repeatDay > day && day == monthDays(from) {
			day = repeatDay
		}
	}
	next := from
	for i := 1; i <= 1000; i++ {
		switch repeat {
		case TaskRepeatDaily:
			next = next.AddDate(0, 0, 1)
		case TaskRepeatWeekdays:
			next = next.AddDate(0, 0, 1)
			for next.Weekday() == time.Saturday || next.Weekday() == time.Sunday {
				next = next.AddDate(0, 0, 1)
			}
		case TaskRepeatWeekly:
			next = next.AddDate(0, 0, 7)
		case TaskRepeatMonthly:
			first := time.Date(from.Year(), from.Month()+time.Month(i), 1, 0, 0, 0, 0, time.UTC)
			next = first.AddDate(0, 0, min(day, monthDays(first))-1)
		}
		if !next.Before(today) {
			return next, day, true
		}
	}
	return next, day, true
}

// monthDays is how many days the month of t has.
func monthDays(t time.Time) int {
	return time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
}
