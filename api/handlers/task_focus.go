package handlers

import (
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// TaskAttentionFor counts open rows that need action now. Owners and
// admins (manager) also see tasks waiting for their check and unassigned ones.
func TaskAttentionFor(rows []render.TaskRow, manager bool) render.TaskAttention {
	var a render.TaskAttention
	for _, t := range rows {
		switch {
		case t.Overdue:
			a.Overdue++
		case t.DueToday:
			a.DueToday++
		}
		if manager && t.Status == domain.TaskSubmitted {
			a.ToCheck++
		}
		if manager && t.StaffID == 0 {
			a.Unassigned++
		}
	}
	return a
}

// taskFocus is one "needs attention" filter on the open list.
var taskFocus = map[string]struct {
	label   string
	manager bool
	match   func(render.TaskRow) bool
}{
	"overdue":    {"overdue", false, func(t render.TaskRow) bool { return t.Overdue }},
	"today":      {"due today", false, func(t render.TaskRow) bool { return t.DueToday }},
	"check":      {"waiting for your check", true, func(t render.TaskRow) bool { return t.Status == domain.TaskSubmitted }},
	"unassigned": {"unassigned", true, func(t render.TaskRow) bool { return t.StaffID == 0 }},
}

// FocusTasks keeps the rows matching focus. An unknown focus, or a
// managers-only one for staff, keeps every row and returns focus "".
func FocusTasks(rows []render.TaskRow, focus string, manager bool) (string, string, []render.TaskRow) {
	f, ok := taskFocus[focus]
	if !ok || (f.manager && !manager) {
		return "", "", rows
	}
	kept := rows[:0:0]
	for _, t := range rows {
		if f.match(t) {
			kept = append(kept, t)
		}
	}
	return focus, f.label, kept
}
