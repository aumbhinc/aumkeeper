package growth_test

import (
	"os"
	"strings"
	"testing"

	"aumkeeper/internal/growth"
)

func TestTimeSavedNeedsPeopleBothWays(t *testing.T) {
	row := func(method string, people int, seconds float64) growth.TaskRow {
		return growth.TaskRow{Task: "find-reorder", Method: method, FirstTried: people, FirstFinished: people, FirstSeconds: seconds}
	}
	if s := growth.TimeSaved([]growth.TaskRow{row("dashboard", 5, 90), row("direct", 4, 20)})[0]; s.Known {
		t.Errorf("a figure from four people: %+v", s)
	}
	s := growth.TimeSaved([]growth.TaskRow{row("dashboard", 5, 90), row("direct", 5, 120)})[0]
	if !s.Known || s.SavedSeconds() != -30 {
		t.Errorf("slower must show as slower: %+v", s)
	}
	quit := row("direct", 5, 20)
	quit.FirstTried = 50
	if s := growth.TimeSaved([]growth.TaskRow{row("dashboard", 5, 90), quit})[0]; !s.FewerFinished || s.NewFinished != 10 {
		t.Errorf("45 people gave up and it still looks faster: %+v", s)
	}
	for _, s := range growth.TimeSaved(nil) {
		if s.Known {
			t.Errorf("a figure from nobody: %+v", s)
		}
	}
}

// The script offers exactly the tasks the server accepts.
func TestTimingScriptListsEveryTask(t *testing.T) {
	js, err := os.ReadFile("../../api/static/js/task-timing.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range growth.AllTasks() {
		if !strings.Contains(string(js), `["`+task.Key+`", "`+task.Label+`"]`) {
			t.Errorf("the script doesn't offer %q", task.Key)
		}
		if !growth.ValidTask(task.Key) {
			t.Errorf("%q is refused", task.Key)
		}
	}
}
