package handlers

import (
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

func (h *TasksHandler) loadProjects(r *http.Request, v *render.TasksView, today string) {
	store := h.Tasks.Projects()
	if store == nil {
		return
	}
	milestones, err := store.Milestones(r.Context(), workspaceID(r))
	if err != nil {
		v.ProjectsUnavailable = true
		return
	}
	v.ProjectTools = true
	labels := map[int]string{}
	for i := range milestones {
		m := &milestones[i]
		// Names and dates can repeat. Use the same identifiers in both
		// selectors, the progress summary and each task row.
		m.Project += " #" + strconv.Itoa(m.ProjectID)
		m.Title += " #" + strconv.Itoa(m.ID)
		m.Overdue = m.Due < today && (m.Total == 0 || m.Done < m.Total)
		for _, id := range m.TaskIDs {
			labels[id] = m.Project + " / " + m.Title
		}
	}
	// The query groups milestones by project. Empty milestones stay open.
	for start := 0; start < len(milestones); {
		end := start
		first := &milestones[start]
		for end < len(milestones) && milestones[end].ProjectID == first.ProjectID {
			if m := milestones[end]; m.Total > 0 && m.Done == m.Total {
				first.CompletedMilestones++
			}
			end++
		}
		first.MilestoneCount = end - start
		start = end
	}
	v.Milestones = milestones
	for i := range v.Rows {
		v.Rows[i].Milestone = labels[v.Rows[i].ID]
	}
}

func (h *TasksHandler) changeProject(w http.ResponseWriter, r *http.Request, next string, ids []int) {
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManageTeam() || h.Tasks.Projects() == nil {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	f := r.PostForm
	store := h.Tasks.Projects()
	ws := workspaceID(r)
	msg, key := "project_invalid", "err"
	switch f.Get("action") {
	case "move":
		id, err := strconv.Atoi(f.Get("destination"))
		if err == nil && id >= 0 && len(ids) > 0 && store.MoveTasks(r.Context(), ws, ids, id) == nil {
			msg, key = "project_moved", "msg"
		}
	case "milestone":
		m := domain.TaskMilestone{Title: strings.TrimSpace(f.Get("milestone")), Project: strings.TrimSpace(f.Get("project")), Due: f.Get("due"), Target: f.Get("target")}
		id, e := strconv.Atoi(f.Get("project_id"))
		m.ProjectID = id
		_, dueErr := time.Parse(time.DateOnly, m.Due)
		_, targetErr := time.Parse(time.DateOnly, m.Target)
		valid := func(s string) bool { return s != "" && utf8.RuneCountInString(s) <= 100 }
		if e == nil && id >= 0 && valid(m.Title) && dueErr == nil && (id > 0 || (valid(m.Project) && targetErr == nil && m.Target >= m.Due)) {
			if store.AddMilestone(r.Context(), ws, m) == nil {
				msg, key = "milestone_saved", "msg"
			}
		}
	}
	http.Redirect(w, r, withParam(next, key, msg, 0), http.StatusSeeOther)
}
