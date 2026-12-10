package domain

import (
	"slices"
	"time"
)

// Urgency ranks, most urgent first. Lower runs first in a task list.
const (
	UrgencySentBack = iota // checked work returned to be redone
	UrgencyOverdue
	UrgencyDueToday
	UrgencySoon // critical, started, or due tomorrow
	UrgencyHigh
	UrgencyNormal
	UrgencyWaiting // done, waiting for an owner or admin to check it
	UrgencyClosed  // done or cancelled
)

// Urgency answers "what should be done next?" for one task on the given
// business day (midnight UTC, like DueDate).
func (t Task) Urgency(today time.Time) int {
	switch {
	case t.Waiting():
		return UrgencyWaiting
	case !t.Open():
		return UrgencyClosed
	case t.SentBack():
		return UrgencySentBack
	case t.Overdue(today):
		return UrgencyOverdue
	case t.DueDate != nil && t.DueDate.Equal(today):
		return UrgencyDueToday
	case t.Priority == "critical", t.Status == TaskInProgress,
		t.DueDate != nil && t.DueDate.Equal(today.AddDate(0, 0, 1)):
		return UrgencySoon
	case t.Priority == "high":
		return UrgencyHigh
	}
	return UrgencyNormal
}

// SortByUrgency orders tasks so the next thing to do comes first: work sent
// back, then overdue, due today, then critical, started or due tomorrow,
// then high priority, then the rest; work waiting for a check and finished
// work last. Within a rank, the earlier due date, then the higher priority,
// then the older task comes first. Finished tasks keep their given order.
func SortByUrgency(tasks []Task, today time.Time) {
	slices.SortStableFunc(tasks, func(a, b Task) int {
		ua, ub := a.Urgency(today), b.Urgency(today)
		if ua != ub {
			return ua - ub
		}
		if ua == UrgencyClosed {
			return 0
		}
		switch {
		case a.DueDate != nil && b.DueDate == nil:
			return -1
		case a.DueDate == nil && b.DueDate != nil:
			return 1
		case a.DueDate != nil && !a.DueDate.Equal(*b.DueDate):
			return a.DueDate.Compare(*b.DueDate)
		}
		if pa, pb := priorityRank(a.Priority), priorityRank(b.Priority); pa != pb {
			return pb - pa
		}
		return a.CreatedAt.Compare(b.CreatedAt)
	})
}

// priorityRank is the priority's place in TaskPriorities (low = 0), or -1.
func priorityRank(p string) int { return slices.Index(TaskPriorities, p) }
