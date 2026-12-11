package handlers

import (
	"strings"
	"testing"
)

func TestStartupLaunchTasks(t *testing.T) {
	tasks := strings.Join(startupLaunchTasks("food", "5000", "2000", "700"), "\n")
	for _, want := range []string{"$5000", "$2000", "$700", "menu items", "Compliance"} {
		if !strings.Contains(tasks, want) {
			t.Errorf("missing %q", want)
		}
	}
}
