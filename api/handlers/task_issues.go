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

func (h *TasksHandler) attachTaskIssues(r *http.Request, rows []render.TaskRow) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]int, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	issues, err := h.Tasks.TaskIssues(r.Context(), workspaceID(r), ids)
	if err != nil {
		return err
	}
	canWrite := !accountFor(r).PlanEnded
	for i := range rows {
		row := &rows[i]
		row.CanEditIssues = canWrite && (row.Status == domain.TaskTodo || row.Status == domain.TaskInProgress)
		row.Issues = issues[row.ID]
		for _, issue := range row.Issues {
			if issue.Resolved {
				row.IssuesResolved++
			}
		}
		if len(row.Issues) > 0 {
			row.IssueProgress = 100 * row.IssuesResolved / len(row.Issues)
		}
	}
	return nil
}

func (h *TasksHandler) changeIssue(w http.ResponseWriter, r *http.Request) {
	if h.Tasks == nil {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Task issues are temporarily unavailable.", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	next := safeNext(r.PostForm.Get("next"), "/tasks")
	workspace := workspaceID(r)
	msg := "task_issue_added"
	if raw := r.PathValue("issue"); raw == "" {
		err = h.Tasks.AddTaskIssue(r.Context(), workspace, id, r.PostForm.Get("title"))
	} else {
		issueID, parseErr := strconv.Atoi(raw)
		if parseErr != nil || issueID <= 0 {
			http.NotFound(w, r)
			return
		}
		status := r.PostForm.Get("status")
		if status != "resolved" && status != "open" {
			http.Error(w, "Unknown issue status.", http.StatusBadRequest)
			return
		}
		msg = "task_issue_reopened"
		if status == "resolved" {
			msg = "task_issue_resolved"
		}
		err = h.Tasks.SetTaskIssueResolved(r.Context(), workspace, id, issueID, status == "resolved")
	}
	redirectTaskIssueChange(w, r, next, id, msg, err)
}

func redirectTaskIssueChange(w http.ResponseWriter, r *http.Request, next string, taskID int, msg string, err error) {
	var code string
	switch {
	case err == nil:
		target := withParam(next, "msg", msg, 0) + "#task-" + strconv.Itoa(taskID)
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	case errors.Is(err, services.ErrInvalidInput):
		code = "task_issue_title"
	case errors.Is(err, services.ErrTaskNotFound):
		code = "task_issue_missing"
	case errors.Is(err, services.ErrTaskClosed):
		code = "task_issue_closed"
	default:
		log.Println("❌ task issue change:", err)
		code = "task_failed"
	}
	http.Redirect(w, r, withParam(next, "err", code, 0), http.StatusSeeOther)
}
