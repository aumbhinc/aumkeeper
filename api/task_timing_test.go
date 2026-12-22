package api

import "testing"

// The task-timing bar's script is loaded only when TASK_TIMING=on, the
// setting that also opens /measure (review of #1284).
func TestTaskTimingFollowsSetting(t *testing.T) {
	for v, want := range map[string]bool{"": false, "off": false, "true": false, "on": true} {
		t.Setenv("TASK_TIMING", v)
		got := FuncMap()["taskTiming"].(func() bool)()
		if got != want {
			t.Errorf("TASK_TIMING=%q: taskTiming() = %v, want %v", v, got, want)
		}
	}
}
