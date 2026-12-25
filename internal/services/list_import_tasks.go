package services

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

var listPriorities = map[string]string{
	"low": "low", "medium": "medium", "normal": "medium", "high": "high", "critical": "critical", "urgent": "critical",
}

var listRepeats = map[string]string{
	"daily": domain.TaskRepeatDaily, "every day": domain.TaskRepeatDaily,
	"weekdays": domain.TaskRepeatWeekdays, "every weekday": domain.TaskRepeatWeekdays,
	"weekly": domain.TaskRepeatWeekly, "every week": domain.TaskRepeatWeekly,
	"monthly": domain.TaskRepeatMonthly, "every month": domain.TaskRepeatMonthly,
}

var listNever = map[string]bool{"no": true, "none": true, "never": true, "once": true, "one time": true, "does not repeat": true}

// staffNames finds a person on the staff list by full name, first name or
// email. A name two people share finds nobody: -1.
type staffNames map[string]int

func newStaffNames(staff []domain.Staff) (staffNames, map[int]string) {
	full, first, labels := staffNames{}, staffNames{}, map[int]string{}
	add := func(m staffNames, key string, id int) {
		if key == "" {
			return
		}
		if have, ok := m[key]; ok && have != id {
			id = -1
		}
		m[key] = id
	}
	for _, s := range staff {
		if s.Status != "" && s.Status != "active" {
			continue
		}
		labels[s.ID] = strings.Join(strings.Fields(s.FirstName+" "+s.MiddleName+" "+s.LastName), " ")
		add(full, nameKey(labels[s.ID]), s.ID)
		add(full, nameKey(s.FirstName+" "+s.LastName), s.ID)
		add(full, nameKey(s.Email), s.ID)
		add(first, nameKey(s.FirstName), s.ID)
	}
	for k, id := range first {
		if _, ok := full[k]; !ok {
			full[k] = id
		}
	}
	return full, labels
}

func taskListKey(t domain.Task) string {
	due := ""
	if t.DueDate != nil {
		due = t.DueDate.Format("2006-01-02")
	}
	return fmt.Sprintf("%s\n%d\n%s", nameKey(t.Title), t.StaffID, due)
}

func (s *ListImportService) planTasks(ctx context.Context, workspaceID int, plan *ListPlan, recs []listRec) error {
	staff, err := s.Staff.ListStaff(ctx, workspaceID)
	if err != nil {
		return err
	}
	names, labels := newStaffNames(staff)
	seen := map[string]string{}
	have, err := s.Tasks.ListTasks(ctx, workspaceID, repository.TaskFilter{Status: "open"})
	if err != nil {
		return err
	}
	for _, t := range have {
		seen[taskListKey(t)] = "already on your task list"
	}
	country := config.BusinessCountry(ctx)

	for _, rec := range recs {
		row := ListRow{Line: rec.line, cells: [][]string{rec.cells}}
		t := domain.Task{WorkspaceID: workspaceID, Status: domain.TaskTodo, Kind: domain.TaskKindWork}
		var problem error
		note := func(n string) { row.Notes = append(row.Notes, n) }
		assign := func(v string) {
			switch id, ok := names[nameKey(v)]; {
			case !ok:
				note("Nobody on your staff list is called " + v + ", so this task has no one assigned.")
			case id < 0:
				note("More than one person is called " + v + ", so this task has no one assigned. Use the full name to assign it.")
			default:
				t.StaffID = id
			}
		}
		due := func(v string) bool {
			d, ok, bad := listDate(v, plan.Day, country)
			if bad != "" {
				problem = listError(bad)
			}
			if ok && bad == "" {
				t.DueDate = &d
				if d.Before(plan.Day) {
					note("This date has passed, so the task starts overdue.")
				}
			}
			return ok
		}

		if rec.cols != nil {
			t.Title, t.Notes = rec.get("title"), rec.get("notes")
			if v := rec.get("staff"); v != "" && nameKey(v) != "unassigned" {
				assign(v)
			}
			if v := rec.get("due"); v != "" && !due(v) {
				problem = listError("The due date can't be read. Write it such as 2026-12-31.")
			}
			if v := nameKey(rec.get("priority")); v != "" {
				if t.Priority = listPriorities[v]; t.Priority == "" {
					note("Priority set to Medium: use Low, Medium, High or Critical.")
				}
			}
			if v := nameKey(rec.get("repeat")); v != "" && !listNever[v] {
				if t.Repeat = listRepeats[v]; t.Repeat == "" {
					note("It won't repeat: use Daily, Weekdays, Weekly or Monthly.")
				}
			}
		} else {
			// Read from the end, because a comma can be part of what to do:
			// "Clean fryer, grill and hood, Maria, tomorrow".
			cells, set := rec.cells, map[string]bool{}
			for len(cells) > 1 {
				v, what := cells[len(cells)-1], ""
				key := nameKey(v)
				_, person := names[key]
				_, day, _ := listDate(v, plan.Day, country)
				switch {
				case v == "":
				case person:
					what = "staff"
				case listPriorities[key] != "":
					what = "priority"
				case listRepeats[key] != "":
					what = "repeat"
				case day:
					what = "due"
				}
				if v != "" && (what == "" || set[what]) {
					break
				}
				set[what] = true
				switch what {
				case "staff":
					assign(v)
				case "priority":
					t.Priority = listPriorities[key]
				case "repeat":
					t.Repeat = listRepeats[key]
				case "due":
					due(v)
				}
				cells = cells[:len(cells)-1]
			}
			t.Title = strings.Join(cells, ", ")
		}
		t.Title = strings.Join(strings.Fields(t.Title), " ")
		if t.Priority == "" {
			t.Priority = "medium"
		}
		if errs := TaskFieldErrors(t); problem == nil && len(errs) > 0 {
			for _, f := range []string{"title", "notes", "staff", "priority", "repeat"} {
				if errs[f] != "" {
					problem = errors.New(errs[f])
					break
				}
			}
		}

		row.Name, row.task = t.Title, t
		if t.StaffID != 0 {
			row.Details = append(row.Details, labels[t.StaffID])
		} else {
			row.Details = append(row.Details, "Not assigned")
		}
		if t.DueDate != nil {
			row.Details = append(row.Details, "Due "+t.DueDate.Format("Mon, Jan 2, 2006"))
		}
		if t.Priority != "medium" {
			row.Details = append(row.Details, strings.ToUpper(t.Priority[:1])+t.Priority[1:]+" priority")
		}
		if l := domain.TaskRepeatLabel(t.Repeat); l != "" {
			row.Details = append(row.Details, l)
		}
		if where, dup := seen[taskListKey(t)]; problem != nil {
			row.Outcome, row.Reason = ListFix, problem.Error()
		} else if dup {
			row.Outcome, row.Reason = ListSkip, "The same task is "+where+"."
		} else {
			row.Outcome = ListAdd
			seen[taskListKey(t)] = fmt.Sprintf("already on line %d", rec.line)
		}
		plan.Rows = append(plan.Rows, row)
	}
	return nil
}
