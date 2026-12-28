package services

import (
	"context"
	"regexp"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// How far along a task in a list is (#1806).

var listTaskStatuses = map[string]string{
	"to do": domain.TaskTodo, "todo": domain.TaskTodo, "open": domain.TaskTodo, "assigned": domain.TaskTodo, "new": domain.TaskTodo,
	"pending": domain.TaskTodo, "not started": domain.TaskTodo, "incomplete": domain.TaskTodo, "not done": domain.TaskTodo, "overdue": domain.TaskTodo,
	"in progress": domain.TaskInProgress, "started": domain.TaskInProgress, "doing": domain.TaskInProgress,
	"done": domain.TaskDone, "completed": domain.TaskDone, "complete": domain.TaskDone, "finished": domain.TaskDone, "closed": domain.TaskDone,
	"cancelled": domain.TaskCancelled, "canceled": domain.TaskCancelled,
}

var (
	listYes = map[string]bool{"yes": true, "y": true, "true": true, "x": true, "✓": true, "done": true, "completed": true}
	listNo  = map[string]bool{"no": true, "n": true, "false": true, "-": true, "not yet": true}
)

// listDoneMark is how some tools start the notes of a finished task:
// "[Completed on 2026-12-25 at 18:02 UTC]".
var listDoneMark = regexp.MustCompile(`(?i)^\s*\[completed on ([^\]]+)\]`)

// taskProgress is what a row says about how far along its task is. at is nil
// when the row doesn't say when it was finished: no day is made up.
type taskProgress struct {
	status  string
	at      *time.Time
	problem error
	skip    string
	notes   []string
}

// readTaskProgress reads the Status column first, then the completed one,
// then the mark some tools leave at the start of the notes.
func readTaskProgress(rec listRec, day, now time.Time, loc *time.Location, country string) taskProgress {
	p := taskProgress{status: domain.TaskTodo}
	status := nameKey(strings.NewReplacer("-", " ", "_", " ").Replace(rec.get("status")))
	known := listTaskStatuses[status]
	if status != "" && known == "" {
		p.notes = append(p.notes, "Its status wasn't read: use To do, In progress or Done.")
	}
	when := rec.get("done")
	switch key := nameKey(when); {
	case listYes[key]:
		p.status, when = domain.TaskDone, ""
	case listNo[key]:
		when = ""
	case when != "":
		p.status = domain.TaskDone
	}
	if when == "" {
		if m := listDoneMark.FindStringSubmatch(rec.get("notes")); m != nil {
			p.status, when = domain.TaskDone, m[1]
		}
	}
	if known == domain.TaskCancelled {
		p.status, p.skip = domain.TaskTodo, "This task was cancelled, so it is left out."
		return p
	}
	if known != "" {
		p.status = known
	}
	if p.status != domain.TaskDone || when == "" {
		return p
	}
	at, problem := listMoment(when, day, loc, country)
	switch {
	case problem != "":
		p.problem = listError(problem)
	case at.After(now):
		p.problem = listError("The day it was completed hasn't happened yet. Correct the day, or set the status to To do.")
	default:
		p.at = &at
	}
	return p
}

// listMoment reads when something was finished. A time without a zone is the
// business's own, and a day alone is that day there.
func listMoment(s string, day time.Time, loc *time.Location, country string) (time.Time, string) {
	const unreadable = "The day it was completed can't be read. Write it with its year, such as 2026-12-31."
	s = strings.Join(strings.Fields(strings.Replace(s, " at ", " ", 1)), " ")
	for _, layout := range []string{
		time.RFC3339, "2006-01-02 15:04 UTC", "2006-01-02 15:04:05 UTC", "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05-07",
	} {
		if at, err := time.Parse(layout, s); err == nil {
			return at, ""
		}
	}
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if at, err := time.ParseInLocation(layout, s, loc); err == nil {
			return at, ""
		}
	}
	d, ok, problem := listDate(s, day, country)
	if !ok || problem == "" && !dayHasYear(s, day, country) {
		return time.Time{}, unreadable
	}
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc), problem
}

// finishedTaskKey tells finished tasks apart by when they were finished: the
// same work can be done many times.
func finishedTaskKey(t domain.Task) string {
	at := ""
	if t.CompletedAt != nil {
		at = t.CompletedAt.UTC().Format(time.RFC3339Nano)
	}
	return taskListKey(t) + "\n" + at
}

// finishedTaskKeys are the finished tasks already saved, read only when the
// list can have finished ones.
func (s *ListImportService) finishedTaskKeys(ctx context.Context, workspaceID int, recs []listRec) (map[string]string, error) {
	keys := map[string]string{}
	for _, rec := range recs {
		if rec.get("status") == "" && rec.get("done") == "" && !listDoneMark.MatchString(rec.get("notes")) {
			continue
		}
		have, err := s.Tasks.ListTasks(ctx, workspaceID, repository.TaskFilter{Status: domain.TaskDone})
		if err != nil {
			return nil, err
		}
		for _, t := range have {
			keys[finishedTaskKey(t)] = "already on your task list"
		}
		break
	}
	return keys, nil
}
