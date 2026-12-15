package handlers

import (
	"strings"
	"testing"
)

// Amounts read like the rest of the plan: thousands separators, never
// "$9000" next to a "$6,250" break-even (#700).
func TestStartupLaunchTasksFormatAmounts(t *testing.T) {
	var tasks strings.Builder
	for _, task := range startupLaunchTasks("retail", 9000, 125000, 2500) {
		tasks.WriteString(task.Text)
		tasks.WriteByte('\n')
	}
	for _, want := range []string{"$9,000", "$125,000", "$2,500"} {
		if !strings.Contains(tasks.String(), want) {
			t.Errorf("missing %q in:\n%s", want, tasks.String())
		}
	}
	for _, bad := range []string{"$9000", "$125000", "$2500"} {
		if strings.Contains(tasks.String(), bad) {
			t.Errorf("unformatted amount %q in:\n%s", bad, tasks.String())
		}
	}
}

func TestStartupLaunchTasks(t *testing.T) {
	var tasks strings.Builder
	for _, task := range startupLaunchTasks("food", 5000, 2000, 700) {
		tasks.WriteString(task.Text)
		tasks.WriteByte('\n')
	}
	for _, want := range []string{"$5,000", "$2,000", "$700", "menu items", "Compliance"} {
		if !strings.Contains(tasks.String(), want) {
			t.Errorf("missing %q", want)
		}
	}
}
