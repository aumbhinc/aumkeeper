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
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// TasksHandler serves the task pages:
//
//	GET  /tasks?status=open|done|all&staff=ID  task list
//	GET  /addtask?staff=ID                      add task form
//	POST /addtask                               create a task
//	POST /tasks/{id}/action  (action=start|done|reopen, or cancel with
//	                          an optional reason: owners and admins)
//	POST /tasks/{id}/delete  (owners and admins)
//
// The POST routes take an optional "next" field: the local page to go back
// to afterwards (for example the staff page).
type TasksHandler struct {
	Renderer *render.Renderer
	Tasks    *services.TaskService  // nil when no database is configured
	Staff    *services.StaffService // for the assignee choices
	Location *time.Location
	Now      func() time.Time
}

func NewTasksHandler(r *render.Renderer, tasks *services.TaskService, staff *services.StaffService, loc *time.Location) *TasksHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &TasksHandler{Renderer: r, Tasks: tasks, Staff: staff, Location: loc, Now: time.Now}
}

// TaskNotices are the messages after a task change, keyed by the msg
// parameter (shared with the staff page).
var TaskNotices = map[string]string{
	"project_moved": "Selected tasks moved.", "milestone_saved": "Saved. Add more to-dos under the milestone, or tick tasks and choose Move to milestone.",
	"project_tasks_added": "Added to the milestone.",
	"project_updated":     "Project updated.", "milestone_updated": "Milestone updated.",
	"task_added":          "Task added.",
	"task_start":          "Task started.",
	"task_done":           "Task marked done. If it needs checking, it's now waiting for an owner or admin.",
	"task_approve":        "Checked and approved. The task is done.",
	"task_sendback":       "Sent back with your note.",
	"task_reopen":         "Task reopened.",
	"task_cancel":         "Task cancelled. It won't count for or against anyone.",
	"task_deleted":        "Task deleted.",
	"reviewed":            "Rating saved.",
	"media_added":         "Added to the task.",
	"media_removed":       "Removed from the task.",
	"task_added_nomedia":  "Task added, but its photos and videos couldn't be saved. Add them again from the task.",
	"task_issue_added":    "Issue added.",
	"task_issue_resolved": "Issue resolved.",
	"task_issue_reopened": "Issue reopened.",
	"task_issue_deleted":  "Issue deleted.",
	"task_updated":        "Task updated.",
	"task_comment_added":  "Comment added.",
	"task_bulk_assigned":  "Selected tasks reassigned.",
	"task_bulk_cancelled": "Selected tasks cancelled.",
}

// TaskErrors are the messages after a failed task change, keyed by the
// err parameter.
var TaskErrors = map[string]string{
	"project_invalid":       "No changes saved. Check the selection and make sure the milestone falls on or before the project target.",
	"project_tasks_invalid": "Nothing added. Type a to-do of up to 200 characters.",
	"task_not_placed":       "The task was saved, but not its milestone. Choose Edit on the task to try again.",
	"task_missing":          "That task no longer exists.",
	"task_forbidden":        "Only owners and admins can delete tasks.",
	"task_cancel_forbidden": "Only owners and admins can cancel tasks.",
	"task_check_forbidden":  "Only owners and admins can check work.",
	"task_note_needed":      "Say what needs fixing before sending it back.",
	"task_closed":           "That task is already done or cancelled. Reopen it first.",
	"task_failed":           "Something went wrong. Please try again.",
	"media_big":             "Those files are too big together. Add up to 100 MB at a time (about two short videos).",
	"media_bad":             "That couldn't be added. Use a photo (JPEG, PNG, GIF, WebP), a video (MP4, MOV, WebM) up to 50 MB, or a full link.",
	"media_none":            "Choose a photo or video, or paste a link.",
	"media_full":            "A task can have up to 6 photos, videos and links. Remove one first.",
	"media_forbidden":       "You can only remove what you added.",
	"task_issue_title":      "Enter an issue title of 1 to 200 characters.",
	"task_issue_missing":    "That task or issue no longer exists.",
	"task_issue_closed":     "Issues can be changed while a task is assigned or in progress.",
	"task_not_yours":        "Only the person assigned, or an owner or admin, can update this task.",
	"task_edit_forbidden":   "Only owners and admins can edit tasks.",
	"task_comment_body":     "Write a comment of up to 1,000 characters.",
	"task_bulk_none":        "Select at least one task (up to 200).",
	"task_bulk_staff":       "Choose someone on your team.",
	"task_edit_closed":      "Finished and cancelled tasks can't be edited. Reopen it first.",
}

func (h *TasksHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/addtask" && r.Method == http.MethodGet:
		if r.URL.Query().Get("view") == "maintenance" {
			h.showForm(w, r, render.TaskForm{Maintenance: true, NeedsCheck: true, Priority: "medium"}, nil, maintenanceURL)
			return
		}
		h.showForm(w, r, render.TaskForm{StaffID: r.URL.Query().Get("staff"), Priority: "medium", MilestoneID: r.URL.Query().Get("milestone")}, nil, r.URL.Query().Get("next"))
	case r.URL.Path == "/addtask" && r.Method == http.MethodPost:
		h.create(w, r)
	case r.URL.Path == "/tasks" && r.Method == http.MethodGet:
		h.list(w, r)
	case r.Pattern == "GET /tasks/{id}/media/{mid}" && h.Tasks != nil:
		h.serveMedia(w, r)
	case r.Pattern == "POST /tasks/{id}/media" && h.Tasks != nil:
		h.postMedia(w, r)
	case r.Pattern == "POST /tasks/{id}/media/{mid}/delete" && h.Tasks != nil:
		h.deleteMedia(w, r)
	case r.Pattern == "POST /tasks/{id}/comments":
		h.comment(w, r)
	case r.Pattern == "POST /tasks/bulk":
		h.bulk(w, r)
	case r.Pattern == "GET /tasks/{id}/edit" || r.Pattern == "POST /tasks/{id}/edit":
		h.edit(w, r)
	case r.Pattern == "POST /tasks/{id}/issues" || r.Pattern == "POST /tasks/{id}/issues/{issue}/status" ||
		r.Pattern == "POST /tasks/{id}/issues/{issue}/delete":
		h.changeIssue(w, r)
	case r.Method == http.MethodPost && r.PathValue("id") != "":
		h.act(w, r)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *TasksHandler) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	maintenance := q.Get("view") == "maintenance"
	if maintenance && q.Has("order") {
		h.maintenanceOrder(w, r)
		return
	}
	view := render.TasksView{
		Filter: q.Get("status"),
		Notice: cmp.Or(listNotice(r, services.ListTasks), TaskNotices[q.Get("msg")]),
		Error:  TaskErrors[q.Get("err")],
		Staff:  h.staffOptions(r),
		Next:   r.URL.RequestURI(),
	}
	if view.Filter != "done" && view.Filter != "all" && view.Filter != "cancelled" {
		view.Filter = "open"
	}
	view.StaffFilter, _ = strconv.Atoi(q.Get("staff"))
	view.Query = strings.TrimSpace(q.Get("q"))
	if utf8.RuneCountInString(view.Query) > 100 {
		view.Query = string([]rune(view.Query)[:100])
	}
	if acct, ok := AccountFrom(r.Context()); ok {
		view.CanDelete = acct.CanManageTeam()
	}
	view.BulkMax = services.TaskBulkMax

	if h.Tasks == nil {
		view.Unavailable = true
	} else {
		f := repository.TaskFilter{StaffID: view.StaffFilter, Status: view.Filter, Query: view.Query}
		if maintenance {
			f.Kind = domain.TaskKindMaintenance
		}
		if f.Status == "all" {
			f.Status = ""
		}
		tasks, err := h.Tasks.ListTasks(r.Context(), workspaceID(r), f)
		if err != nil {
			log.Println("❌ ListTasks error:", err)
			view.Unavailable = true
		}
		loc := config.BusinessLocation(r.Context(), h.Location)
		domain.SortByUrgency(tasks, config.BusinessDate(h.Now(), loc))
		view.Rows = TaskRows(tasks, h.Now(), loc)
		if !maintenance && view.CanDelete && !view.Unavailable {
			h.loadProjects(r, &view, config.BusinessDate(h.Now(), loc).Format(time.DateOnly))
		}
		AttachTaskMedia(r, h.Tasks, view.Rows)
		MarkTaskPermissions(r, h.Tasks, view.Rows)
		if err := AttachTaskIssues(r, h.Tasks, view.Rows); err != nil {
			log.Println("❌ list task issues:", err)
			view.IssuesUnavailable = true
		}
		if !maintenance && view.Filter == "open" {
			view.Attention = TaskAttentionFor(view.Rows, view.CanDelete)
			focus := q.Get("focus")
			if view.IssuesUnavailable && focus == "issues" {
				focus = ""
			}
			view.Focus, view.FocusLabel, view.Rows = FocusTasks(view.Rows, focus, view.CanDelete)
		}
		if err := AttachTaskComments(r, h.Tasks, view.Rows, loc); err != nil {
			log.Println("❌ list task comments:", err)
		}
		if view.ByProject = view.ProjectTools && q.Get("view") == "project"; view.ByProject {
			nestTasks(&view)
		}
	}

	page, title := "tasks", "Aum To-Do"
	if maintenance {
		page, title = "maintenance", "Maintenance Portal"
	}
	h.Renderer.OK(w, page, &render.RenderData{
		Title: title, Description: "Work assigned to your staff", Page: "tasks",
		Account: accountFor(r), Auth: render.AuthView{UserEmail: accountFor(r).Email}, Tasks: view,
	})
}

func (h *TasksHandler) showForm(w http.ResponseWriter, r *http.Request, form render.TaskForm, errs map[string]string, next string) {
	status := http.StatusOK
	if len(errs) > 0 {
		status = http.StatusUnprocessableEntity
	}
	view := render.TasksView{
		Form: form, Errors: errs, Staff: h.staffOptions(r), Next: safeNext(next, "/tasks"),
		Unavailable: h.Tasks == nil,
	}
	view.MilestoneChoices, _ = h.milestoneChoices(r)
	for _, p := range domain.TaskPriorities {
		view.Priorities = append(view.Priorities, render.Option{Value: p, Label: strings.ToUpper(p[:1]) + p[1:]})
	}
	for _, v := range domain.TaskRepeats {
		label := map[string]string{"": "Does not repeat", "daily": "Every day", "weekdays": "Every weekday (Mon–Fri)", "weekly": "Every week", "monthly": "Every month"}[v]
		view.Repeats = append(view.Repeats, render.Option{Value: v, Label: label})
	}
	title := "Add Task"
	if form.Maintenance {
		title = "Report a maintenance issue"
	}
	if form.EditID != 0 {
		title = "Edit Task"
	}
	h.Renderer.RenderStatus(w, status, "addtask", &render.RenderData{
		Title: title, Description: "Assign work to your staff", Page: "addtask",
		Account: accountFor(r), Auth: render.AuthView{UserEmail: accountFor(r).Email}, Tasks: view,
	})
}

func (h *TasksHandler) create(w http.ResponseWriter, r *http.Request) {
	if h.Tasks == nil {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Database is unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
		return
	}
	tooBig, err := parseTaskForm(w, r)
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if tooBig {
		h.showForm(w, r, render.TaskForm{Priority: "medium"}, map[string]string{"media": TaskErrors["media_big"] + " Please fill in the task again."}, "")
		return
	}
	if err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	form, t, errs := taskFromForm(r)
	milestone, _ := h.chosenMilestone(r, &form, errs)
	next := r.PostFormValue("next")
	if r.PostFormValue("maintenance") == "1" {
		form.Maintenance = true
		t.Kind = domain.TaskKindMaintenance
		next = maintenanceURL
	}
	t.WorkspaceID = workspaceID(r)
	if acct, ok := AccountFrom(r.Context()); ok {
		t.CreatedBy = acct.User.ID
	}
	media, files, problem := readTaskMedia(r)
	if problem != "" {
		errs["media"] = problem
	}
	if len(media) > 0 && !h.Tasks.HasMedia() {
		errs["media"] = "Photos and videos can't be added right now."
	}
	// The task is checked before it's saved, so a bad file never leaves a
	// task half made.
	if len(errs) > 0 {
		if files > 0 && errs["media"] == "" {
			errs["media"] = "Choose your photos and videos again after fixing the form."
		}
		h.showForm(w, r, form, errs, next)
		return
	}

	created, err := h.Tasks.CreateTask(r.Context(), t)
	var te services.TaskErrors
	if errors.As(err, &te) {
		for k, v := range te {
			if _, seen := errs[k]; !seen {
				errs[k] = v
			}
		}
	} else if err != nil {
		log.Println("❌ CreateTask error:", err)
		errs["form"] = "The task could not be saved. Please try again."
	}
	if len(errs) > 0 {
		if files > 0 && errs["media"] == "" {
			errs["media"] = "Choose your photos and videos again after fixing the form."
		}
		h.showForm(w, r, form, errs, next)
		return
	}
	msg := "task_added"
	if len(media) > 0 {
		if err := h.Tasks.AddMedia(r.Context(), workspaceID(r), created.ID, t.CreatedBy, media); err != nil {
			log.Println("❌ add task media error:", err)
			msg = "task_added_nomedia"
		}
	}
	key := "msg"
	if milestone > 0 {
		if err := h.Tasks.Projects().MoveTasks(r.Context(), workspaceID(r), []int{created.ID}, milestone); err != nil {
			log.Println("❌ put new task under milestone:", err)
			msg, key = "task_not_placed", "err"
		}
	}
	http.Redirect(w, r, withParam(safeNext(next, "/tasks"), key, msg, created.StaffID), http.StatusSeeOther)
}

func (h *TasksHandler) act(w http.ResponseWriter, r *http.Request) {
	if h.Tasks == nil {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Database is unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	next := safeNext(r.PostFormValue("next"), "/tasks")
	staffID, _ := strconv.Atoi(r.PostFormValue("staff"))

	var msg string
	if strings.HasSuffix(r.URL.Path, "/delete") {
		if acct, ok := AccountFrom(r.Context()); ok && !acct.CanManageTeam() {
			http.Redirect(w, r, withParam(next, "err", "task_forbidden", staffID), http.StatusSeeOther)
			return
		}
		err, msg = h.Tasks.DeleteTask(r.Context(), workspaceID(r), id), "deleted"
	} else if msg = r.PostFormValue("action"); msg == "cancel" {
		if acct, ok := AccountFrom(r.Context()); ok && !acct.CanManageTeam() {
			http.Redirect(w, r, withParam(next, "err", "task_cancel_forbidden", staffID), http.StatusSeeOther)
			return
		}
		err = h.Tasks.CancelTask(r.Context(), workspaceID(r), id, r.PostFormValue("reason"))
	} else if msg == "approve" || msg == "sendback" {
		acct, ok := AccountFrom(r.Context())
		if ok && !acct.CanManageTeam() {
			http.Redirect(w, r, withParam(next, "err", "task_check_forbidden", staffID), http.StatusSeeOther)
			return
		}
		err = h.Tasks.CheckTask(r.Context(), workspaceID(r), id, msg == "approve", r.PostFormValue("note"), acct.User)
		if errors.Is(err, services.ErrInvalidInput) {
			http.Redirect(w, r, withParam(next, "err", "task_note_needed", staffID), http.StatusSeeOther)
			return
		}
	} else {
		if !h.mayWork(w, r, id, next) {
			return
		}
		err = h.Tasks.ApplyAction(r.Context(), workspaceID(r), id, msg)
	}

	switch {
	case errors.Is(err, services.ErrInvalidInput):
		http.Error(w, "Unknown action", http.StatusBadRequest)
	case errors.Is(err, services.ErrTaskNotFound):
		http.Redirect(w, r, withParam(next, "err", "task_missing", staffID), http.StatusSeeOther)
	case errors.Is(err, services.ErrTaskClosed):
		http.Redirect(w, r, withParam(next, "err", "task_closed", staffID), http.StatusSeeOther)
	case err != nil:
		log.Println("❌ Task action error:", err)
		http.Redirect(w, r, withParam(next, "err", "task_failed", staffID), http.StatusSeeOther)
	default:
		http.Redirect(w, r, withParam(next, "msg", "task_"+msg, staffID), http.StatusSeeOther)
	}
}

func (h *TasksHandler) staffOptions(r *http.Request) []render.Option {
	if h.Staff == nil {
		return nil
	}
	staff, err := h.Staff.ListStaff(r.Context(), workspaceID(r))
	if err != nil {
		log.Println("❌ ListStaff error:", err)
		return nil
	}
	var out []render.Option
	for _, s := range staff {
		if s.Status != "" && s.Status != "active" {
			continue
		}
		out = append(out, render.Option{
			Value: strconv.Itoa(s.ID),
			Label: strings.Join(strings.Fields(s.FirstName+" "+s.MiddleName+" "+s.LastName), " "),
		})
	}
	return out
}

// TaskRows turns tasks into display rows. now is shown in loc.
func TaskRows(tasks []domain.Task, now time.Time, loc *time.Location) []render.TaskRow {
	local := now.In(loc)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	var rows []render.TaskRow
	for _, t := range tasks {
		row := render.TaskRow{
			ID: t.ID, Title: t.Title, Notes: t.Notes, PickupOrderID: t.PickupOrderID,
			StaffID: t.StaffID, StaffName: t.StaffName,
			Priority: t.Priority, PriorityLabel: priorityLabel(t.Priority),
			Status: t.Status, StatusLabel: statusLabel(t.Status),
			Overdue:  t.Overdue(today),
			Training: t.Kind == domain.TaskKindTraining,

			NeedsCheck: t.NeedsCheck,
			// The server checks again; MarkTaskPermissions narrows this
			// for staff viewing other people's tasks.
			CanWork:     true,
			RepeatLabel: domain.TaskRepeatLabel(t.Repeat),
		}
		if t.Kind == domain.TaskKindMaintenance {
			row.Maintenance = true
			row.Reported = t.CreatedAt.In(loc).Format("Jan 2, 2006")
		}
		if t.SentBack() {
			row.CheckNote = t.CheckNote
		}
		if t.Status == domain.TaskCancelled {
			row.CancelReason = t.CancelReason
		} else if t.Status == domain.TaskDone {
			if t.CompletedAt != nil {
				row.Due = "Done " + t.CompletedAt.In(loc).Format("Jan 2")
			}
		} else if t.DueDate != nil {
			switch days := int(t.DueDate.Sub(today).Hours() / 24); {
			case days < 0:
				row.Due = "Overdue · " + t.DueDate.Format("Jan 2")
			case days == 0:
				row.Due = "Due today"
				row.DueToday = true
			case days == 1:
				row.Due = "Due tomorrow"
			default:
				row.Due = "Due " + t.DueDate.Format("Jan 2")
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func priorityLabel(p string) string {
	if p == "" {
		return ""
	}
	return strings.ToUpper(p[:1]) + p[1:] + " priority"
}

func statusLabel(s string) string {
	switch s {
	case domain.TaskInProgress:
		return "In progress"
	case domain.TaskSubmitted:
		return "Waiting for check"
	case domain.TaskDone:
		return "Done"
	case domain.TaskCancelled:
		return "Cancelled"
	default:
		return "Assigned"
	}
}

// safeNext returns next if it is a path on this site, otherwise fallback.
// It refuses "//host" and "/\host", which browsers treat as other sites.
func safeNext(next, fallback string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return fallback
	}
	u, err := url.Parse(next)
	if err != nil || u.Host != "" || u.Scheme != "" {
		return fallback
	}
	return next
}

// withParam sets key=value on a local URL (dropping any old msg / err), and
// on the staff page keeps the chosen staff member selected.
func withParam(target, key, value string, staffID int) string {
	u, err := url.Parse(target)
	if err != nil {
		return target
	}
	q := u.Query()
	q.Del("msg")
	q.Del("err")
	q.Set(key, value)
	if u.Path == "/staffs" && staffID > 0 {
		q.Set("staff", strconv.Itoa(staffID))
	}
	u.RawQuery = q.Encode()
	return u.RequestURI()
}

// accountFor is the signed-in user's account bar (empty when signed out).
func accountFor(r *http.Request) render.AccountBar {
	if acct, ok := AccountFrom(r.Context()); ok {
		return accountBar(acct)
	}
	return render.AccountBar{}
}

// taskFromForm reads the fields shared by the add and edit forms.
func taskFromForm(r *http.Request) (render.TaskForm, domain.Task, map[string]string) {
	form := render.TaskForm{
		Title:    r.PostFormValue("title"),
		Notes:    r.PostFormValue("notes"),
		StaffID:  r.PostFormValue("staff"),
		Priority: r.PostFormValue("priority"),
		DueDate:  strings.TrimSpace(r.PostFormValue("dueDate")),

		NeedsCheck: r.PostFormValue("needsCheck") != "",
		Repeat:     r.PostFormValue("repeat"),
	}
	t := domain.Task{Title: form.Title, Notes: form.Notes, Priority: form.Priority, NeedsCheck: form.NeedsCheck, Repeat: form.Repeat}
	errs := map[string]string{}
	if form.StaffID != "" {
		id, err := strconv.Atoi(form.StaffID)
		if err != nil || id <= 0 {
			errs["staff"] = "Choose a staff member."
		}
		t.StaffID = id
	}
	if form.DueDate != "" {
		d, err := time.Parse("2006-01-02", form.DueDate)
		if err != nil || d.Year() < 2000 || d.Year() > 2100 {
			errs["dueDate"] = "Enter a date like 2026-12-31."
		} else {
			t.DueDate = &d
		}
	}
	for k, v := range services.TaskFieldErrors(t) {
		if _, seen := errs[k]; !seen {
			errs[k] = v
		}
	}
	return form, t, errs
}
