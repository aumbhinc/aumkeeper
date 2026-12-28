package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// edit shows and saves the edit form for an open task. Only owners and
// admins edit tasks, as only they assign them.
func (h *TasksHandler) edit(w http.ResponseWriter, r *http.Request) {
	if h.Tasks == nil {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Database is unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
	}
	next := safeNext(r.FormValue("next"), "/tasks")
	if acct, ok := AccountFrom(r.Context()); ok && !acct.CanManageTeam() {
		http.Redirect(w, r, withParam(next, "err", "task_edit_forbidden", 0), http.StatusSeeOther)
		return
	}
	task, err := h.Tasks.GetTask(r.Context(), workspaceID(r), id)
	switch {
	case errors.Is(err, services.ErrTaskNotFound):
		http.Redirect(w, r, withParam(next, "err", "task_missing", 0), http.StatusSeeOther)
		return
	case err != nil:
		log.Println("❌ edit task: get:", err)
		http.Redirect(w, r, withParam(next, "err", "task_failed", 0), http.StatusSeeOther)
		return
	case task.Status != domain.TaskTodo && task.Status != domain.TaskInProgress:
		http.Redirect(w, r, withParam(next, "err", "task_edit_closed", 0), http.StatusSeeOther)
		return
	}

	if r.Method != http.MethodPost {
		form := render.TaskForm{
			EditID: id, Title: task.Title, Notes: task.Notes, Priority: task.Priority,
			NeedsCheck: task.NeedsCheck, Repeat: task.Repeat,
		}
		if task.StaffID != 0 {
			form.StaffID = strconv.Itoa(task.StaffID)
		}
		if task.DueDate != nil {
			form.DueDate = task.DueDate.Format("2006-01-02")
		}
		if _, current := h.milestoneChoices(r); current[id] != 0 {
			form.MilestoneID = strconv.Itoa(current[id])
		}
		h.showForm(w, r, form, nil, next)
		return
	}

	form, t, errs := taskFromForm(r)
	form.EditID = id
	milestone, place := h.chosenMilestone(r, &form, errs)
	t.ID, t.WorkspaceID = id, workspaceID(r)
	if len(errs) == 0 {
		err := h.Tasks.UpdateTask(r.Context(), t)
		var te services.TaskErrors
		switch {
		case err == nil:
			key, msg := "msg", "task_updated"
			if acct, ok := AccountFrom(r.Context()); place && ok && acct.CanManageTeam() && h.Tasks.Projects() != nil {
				if err := h.Tasks.Projects().MoveTasks(r.Context(), workspaceID(r), []int{id}, milestone); err != nil {
					log.Println("❌ move edited task:", err)
					key, msg = "err", "task_not_placed"
				}
			}
			target := withParam(next, key, msg, 0) + "#task-" + strconv.Itoa(id)
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		case errors.As(err, &te):
			for k, v := range te {
				errs[k] = v
			}
		case errors.Is(err, services.ErrTaskClosed):
			http.Redirect(w, r, withParam(next, "err", "task_edit_closed", 0), http.StatusSeeOther)
			return
		case errors.Is(err, services.ErrTaskNotFound):
			http.Redirect(w, r, withParam(next, "err", "task_missing", 0), http.StatusSeeOther)
			return
		default:
			log.Println("❌ edit task:", err)
			errs["form"] = "The task could not be saved. Please try again."
		}
	}
	h.showForm(w, r, form, errs, next)
}

// mayWork reports whether the signed-in user may start, finish, reopen or
// change issues on task id. On false it has already redirected.
func (h *TasksHandler) mayWork(w http.ResponseWriter, r *http.Request, id int, next string) bool {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.CanManageTeam() {
		return true
	}
	task, err := h.Tasks.GetTask(r.Context(), workspaceID(r), id)
	if errors.Is(err, services.ErrTaskNotFound) {
		return true // the action itself reports it missing
	}
	allowed := false
	if err == nil {
		allowed, err = h.Tasks.MayWork(r.Context(), acct, task)
	}
	if err != nil {
		log.Println("❌ task permission check:", err)
		http.Redirect(w, r, withParam(next, "err", "task_failed", 0), http.StatusSeeOther)
		return false
	}
	if !allowed {
		http.Redirect(w, r, withParam(next, "err", "task_not_yours", 0), http.StatusSeeOther)
	}
	return allowed
}

// MarkTaskPermissions sets CanWork on each row: owners and admins may work
// any task; everyone else only tasks assigned to their staff record. Call
// it before AttachTaskIssues, which uses CanWork.
func MarkTaskPermissions(r *http.Request, tasks *services.TaskService, rows []render.TaskRow) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.CanManageTeam() || tasks == nil {
		for i := range rows {
			rows[i].CanWork = true
		}
		return
	}
	mine, err := tasks.MyStaffID(r.Context(), acct)
	if err != nil {
		log.Println("❌ task permissions:", err)
	}
	for i := range rows {
		rows[i].CanWork = mine != 0 && rows[i].StaffID == mine
	}
}
