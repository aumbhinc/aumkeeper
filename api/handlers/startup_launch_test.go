package handlers

import (
	"strings"
	"testing"
)

func TestStartupLaunchTasks(t *testing.T) {
	var tasks strings.Builder
	for _, task := range startupLaunchTasks("food", "5000", "2000", "700") {
		tasks.WriteString(task.Text)
		tasks.WriteByte('\n')
	}
	for _, want := range []string{"$5000", "$2000", "$700", "menu items", "Compliance"} {
		if !strings.Contains(tasks.String(), want) {
			t.Errorf("missing %q", want)
		}
	}
}
