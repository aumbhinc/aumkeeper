package handlers

import (
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

func TestTaskAttentionAndFocus(t *testing.T) {
	rows := []render.TaskRow{
		{ID: 1, StaffID: 2, Overdue: true, Status: domain.TaskSubmitted},
		{ID: 2, StaffID: 0, DueToday: true, Status: "todo"},
		{ID: 3, StaffID: 2, Status: "in_progress"},
	}
	if got, want := TaskAttentionFor(rows, true), (render.TaskAttention{Overdue: 1, DueToday: 1, ToCheck: 1, Unassigned: 1}); got != want {
		t.Fatalf("manager attention %+v, want %+v", got, want)
	}
	if got := TaskAttentionFor(rows, false); got.ToCheck != 0 || got.Unassigned != 0 || got.Overdue != 1 {
		t.Fatalf("staff should not count manager-only items: %+v", got)
	}
	for _, tc := range []struct {
		focus   string
		manager bool
		ids     []int
		label   string
	}{
		{"overdue", false, []int{1}, "overdue"},
		{"today", false, []int{2}, "due today"},
		{"check", true, []int{1}, "waiting for your check"},
		{"unassigned", true, []int{2}, "unassigned"},
		{"check", false, []int{1, 2, 3}, ""},
		{"bogus", true, []int{1, 2, 3}, ""},
	} {
		focus, label, kept := FocusTasks(rows, tc.focus, tc.manager)
		if label != tc.label || (label == "") != (focus == "") || len(kept) != len(tc.ids) {
			t.Errorf("%s/%v: focus %q label %q kept %d", tc.focus, tc.manager, focus, label, len(kept))
			continue
		}
		for i, r := range kept {
			if r.ID != tc.ids[i] {
				t.Errorf("%s: row %d is %d", tc.focus, i, r.ID)
			}
		}
	}
	if len(rows) != 3 || rows[0].ID != 1 {
		t.Fatal("FocusTasks changed the input slice")
	}
}
