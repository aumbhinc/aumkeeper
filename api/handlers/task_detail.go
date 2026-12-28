package handlers

import (
	"cmp"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// detail shows one task in full. Anyone who can see the task list can open
// it; what they may change on it follows the same rules as the list.
func (h *TasksHandler) detail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	back := withoutNotice(safeNext(q.Get("next"), "/tasks"))
	view := render.TasksView{
		Notice: TaskNotices[q.Get("msg")], Error: TaskErrors[q.Get("err")],
		// Actions return here, and this page still knows the way back.
		Next: "/tasks/" + strconv.Itoa(id) + "?" + url.Values{"next": {back}}.Encode(),
		Back: back, DeleteNext: back,
	}
	if !strings.Contains(back, "#") {
		view.Back += "#task-" + strconv.Itoa(id)
	}
	if acct, ok := AccountFrom(r.Context()); ok {
		view.CanDelete = acct.CanManageTeam()
	}
	title, status := "Task", http.StatusOK

	var task domain.Task
	if h.Tasks == nil {
		view.Unavailable = true
	} else if task, err = h.Tasks.GetTask(r.Context(), workspaceID(r), id); errors.Is(err, services.ErrTaskNotFound) {
		http.Redirect(w, r, withParam(back, "err", "task_missing", 0), http.StatusSeeOther)
		return
	} else if err != nil {
		log.Println("❌ task detail:", err)
		view.Unavailable = true
	}
	if view.Unavailable {
		status = http.StatusServiceUnavailable
		w.Header().Set("Retry-After", "30")
	} else {
		title = task.Title
		loc := config.BusinessLocation(r.Context(), h.Location)
		view.Rows = TaskRows([]domain.Task{task}, h.Now(), loc)
		if view.CanDelete {
			h.loadProjects(r, &view, config.BusinessDate(h.Now(), loc).Format(time.DateOnly))
		}
		AttachTaskMedia(r, h.Tasks, view.Rows)
		MarkTaskPermissions(r, h.Tasks, view.Rows)
		if err := AttachTaskIssues(r, h.Tasks, view.Rows); err != nil {
			log.Println("❌ task detail issues:", err)
			view.IssuesUnavailable = true
		}
		if err := AttachTaskComments(r, h.Tasks, view.Rows, loc); err != nil {
			log.Println("❌ task detail comments:", err)
		}
		view.Facts = taskFacts(task, loc)
	}
	h.Renderer.RenderStatus(w, status, "taskdetail", &render.RenderData{
		Title: title, Description: "One task in full", Page: "tasks",
		Account: accountFor(r), Auth: render.AuthView{UserEmail: accountFor(r).Email}, Tasks: view,
	})
}

// taskFacts are the task's particulars, with full dates.
func taskFacts(t domain.Task, loc *time.Location) []render.Option {
	const day, moment = "Mon, Jan 2, 2006", "Mon, Jan 2, 2006, 3:04 PM"
	due := "No due date"
	if t.DueDate != nil {
		due = t.DueDate.Format(day)
	}
	facts := []render.Option{
		{Label: "Assigned to", Value: cmp.Or(t.StaffName, "Unassigned")},
		{Label: "Due", Value: due},
	}
	add := func(label, value string) {
		if value != "" {
			facts = append(facts, render.Option{Label: label, Value: value})
		}
	}
	add("Priority", strings.TrimSuffix(priorityLabel(t.Priority), " priority"))
	add("Repeats", strings.TrimPrefix(domain.TaskRepeatLabel(t.Repeat), "Repeats "))
	if !t.CreatedAt.IsZero() {
		add("Added", t.CreatedAt.In(loc).Format(moment))
	}
	if t.SubmittedAt != nil && t.Status == domain.TaskSubmitted {
		add("Handed in", t.SubmittedAt.In(loc).Format(moment))
	}
	if t.CompletedAt != nil && t.Status == domain.TaskDone {
		add("Done", t.CompletedAt.In(loc).Format(moment))
	}
	return facts
}

// withoutNotice drops an old msg or err from a local path, so going back
// doesn't repeat it.
func withoutNotice(path string) string {
	u, err := url.Parse(path)
	if err != nil {
		return path
	}
	q := u.Query()
	q.Del("msg")
	q.Del("err")
	u.RawQuery = q.Encode()
	return u.String()
}
