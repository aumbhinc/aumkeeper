package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// AttachTaskComments loads each row's comments. CanComment follows
// CanWork, so call MarkTaskPermissions first.
func AttachTaskComments(r *http.Request, tasks *services.TaskService, rows []render.TaskRow, loc *time.Location) error {
	if tasks == nil || len(rows) == 0 {
		return nil
	}
	ids := make([]int, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	comments, err := tasks.TaskComments(r.Context(), workspaceID(r), ids)
	if err != nil {
		return err
	}
	_, signedIn := AccountFrom(r.Context())
	canWrite := !accountFor(r).PlanEnded
	for i := range rows {
		row := &rows[i]
		row.CanComment = signedIn && canWrite && row.CanWork
		for _, c := range comments[row.ID] {
			row.Comments = append(row.Comments, render.TaskCommentRow{
				Author: c.Author, Body: c.Body,
				When: c.CreatedAt.In(loc).Format("Jan 2, 3:04 PM"),
			})
		}
	}
	return nil
}

func (h *TasksHandler) comment(w http.ResponseWriter, r *http.Request) {
	if h.Tasks == nil {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Tasks are temporarily unavailable.", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	next := safeNext(r.PostForm.Get("next"), "/tasks")
	acct, ok := AccountFrom(r.Context())
	if !ok {
		http.Redirect(w, r, withParam(next, "err", "task_failed", 0), http.StatusSeeOther)
		return
	}
	if !h.mayWork(w, r, id, next) {
		return
	}
	switch err := h.Tasks.AddTaskComment(r.Context(), acct, id, r.PostForm.Get("body")); {
	case err == nil:
		http.Redirect(w, r, withParam(next, "msg", "task_comment_added", 0)+"#task-"+strconv.Itoa(id), http.StatusSeeOther)
	case errors.Is(err, services.ErrInvalidInput):
		http.Redirect(w, r, withParam(next, "err", "task_comment_body", 0), http.StatusSeeOther)
	case errors.Is(err, services.ErrTaskNotFound):
		http.Redirect(w, r, withParam(next, "err", "task_missing", 0), http.StatusSeeOther)
	default:
		log.Println("❌ task comment:", err)
		http.Redirect(w, r, withParam(next, "err", "task_failed", 0), http.StatusSeeOther)
	}
}

// bulk reassigns or cancels the selected tasks (owners and admins).
func (h *TasksHandler) bulk(w http.ResponseWriter, r *http.Request) {
	if h.Tasks == nil {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Tasks are temporarily unavailable.", http.StatusServiceUnavailable)
		return
	}
	// A project form holds up to 50 to-dos of 200 characters. At four bytes
	// each, URL-encoded, that is 120 KB before its other fields.
	r.Body = http.MaxBytesReader(w, r.Body, 160<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	next := safeNext(r.PostForm.Get("next"), "/tasks")
	if acct, ok := AccountFrom(r.Context()); ok && !acct.CanManageTeam() {
		http.Redirect(w, r, withParam(next, "err", "task_forbidden", 0), http.StatusSeeOther)
		return
	}
	var ids []int
	for _, raw := range r.PostForm["id"] {
		if id, err := strconv.Atoi(raw); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	if action := r.PostForm.Get("action"); action == "move" || action == "milestone" || action == "add_tasks" || action == "edit_project" || action == "edit_milestone" {
		h.changeProject(w, r, next, ids)
		return
	}
	if len(ids) == 0 {
		http.Redirect(w, r, withParam(next, "err", "task_bulk_none", 0), http.StatusSeeOther)
		return
	}
	var err error
	msg := ""
	switch r.PostForm.Get("action") {
	case "assign":
		staffID := 0
		if raw := strings.TrimSpace(r.PostForm.Get("staff")); raw != "" {
			if staffID, err = strconv.Atoi(raw); err != nil || staffID <= 0 {
				http.Redirect(w, r, withParam(next, "err", "task_bulk_staff", 0), http.StatusSeeOther)
				return
			}
		}
		_, err = h.Tasks.AssignTasks(r.Context(), workspaceID(r), ids, staffID)
		msg = "task_bulk_assigned"
		if errors.Is(err, services.ErrTaskNotFound) {
			http.Redirect(w, r, withParam(next, "err", "task_bulk_staff", 0), http.StatusSeeOther)
			return
		}
	case "cancel":
		_, err = h.Tasks.CancelTasks(r.Context(), workspaceID(r), ids, r.PostForm.Get("reason"))
		msg = "task_bulk_cancelled"
	default:
		http.Error(w, "Unknown action", http.StatusBadRequest)
		return
	}
	switch {
	case errors.Is(err, services.ErrInvalidInput):
		http.Redirect(w, r, withParam(next, "err", "task_bulk_none", 0), http.StatusSeeOther)
	case err != nil:
		log.Println("❌ bulk task action:", err)
		http.Redirect(w, r, withParam(next, "err", "task_failed", 0), http.StatusSeeOther)
	default:
		http.Redirect(w, r, withParam(next, "msg", msg, 0), http.StatusSeeOther)
	}
}
