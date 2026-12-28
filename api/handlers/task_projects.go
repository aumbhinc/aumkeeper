package handlers

import (
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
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
	v.Projects = taskProjects(milestones, today)
	// A project without milestones has nowhere to put a task yet.
	milestones = slices.DeleteFunc(milestones, func(m domain.TaskMilestone) bool { return m.ID == 0 })
	labels, parents := map[int]string{}, map[int]int{}
	for i := range milestones {
		m := &milestones[i]
		// Names and dates can repeat. Use the same identifiers in both
		// selectors, the progress summary and each task row.
		m.Project += " #" + strconv.Itoa(m.ProjectID)
		m.Title += " #" + strconv.Itoa(m.ID)
		m.Overdue = milestoneLate(*m, today)
		for _, id := range m.TaskIDs {
			labels[id], parents[id] = m.Project+" / "+m.Title, m.ID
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
		v.Rows[i].Milestone, v.Rows[i].MilestoneID = labels[v.Rows[i].ID], parents[v.Rows[i].ID]
	}
}

func milestoneLate(m domain.TaskMilestone, today string) bool {
	return m.Due < today && (m.Total == 0 || m.Done < m.Total)
}

// taskProjects nests milestones under their projects. They arrive grouped.
func taskProjects(milestones []domain.TaskMilestone, today string) []render.TaskProject {
	var out []render.TaskProject
	for _, m := range milestones {
		if len(out) == 0 || out[len(out)-1].ID != m.ProjectID {
			out = append(out, render.TaskProject{ID: m.ProjectID, Name: m.Project, Target: m.Target, TargetLabel: longDate(m.Target)})
		}
		if m.ID == 0 {
			continue
		}
		p := &out[len(out)-1]
		if m.Total > 0 && m.Done == m.Total {
			p.Completed++
		}
		p.Done += m.Done
		p.Total += m.Total
		p.Overdue = p.Overdue || milestoneLate(m, today)
		p.Milestones = append(p.Milestones, render.TaskProjectMilestone{
			ID: m.ID, Name: m.Title, Due: m.Due, DueLabel: longDate(m.Due),
			Done: m.Done, Total: m.Total, Overdue: milestoneLate(m, today),
		})
	}
	return out
}

func longDate(iso string) string {
	d, err := time.Parse(time.DateOnly, iso)
	if err != nil {
		return iso
	}
	return d.Format("Jan 2, 2006")
}

// nestTasks puts the listed tasks under their milestones, keeping their
// order. Call it last, once the rows carry their issues and comments.
func nestTasks(v *render.TasksView) {
	byMilestone := map[int][]render.TaskRow{}
	for _, row := range v.Rows {
		byMilestone[row.MilestoneID] = append(byMilestone[row.MilestoneID], row)
	}
	v.Loose = byMilestone[0]
	v.Narrowed = v.Query != "" || v.Focus != "" || v.StaffFilter != 0
	for i := range v.Projects {
		p := &v.Projects[i]
		p.Hidden = v.Narrowed
		for j := range p.Milestones {
			m := &p.Milestones[j]
			m.Rows = byMilestone[m.ID]
			for _, row := range m.Rows {
				m.OpenIssues += len(row.Issues) - row.IssuesResolved
				p.Hidden = false
			}
			p.OpenIssues += m.OpenIssues
		}
	}
}

// milestoneChoices lists where an owner or admin can put a task, and the
// milestone each task is in now.
func (h *TasksHandler) milestoneChoices(r *http.Request) ([]render.Option, map[int]int) {
	if acct, ok := AccountFrom(r.Context()); !ok || !acct.CanManageTeam() || h.Tasks == nil || h.Tasks.Projects() == nil {
		return nil, nil
	}
	milestones, err := h.Tasks.Projects().Milestones(r.Context(), workspaceID(r))
	if err != nil {
		log.Println("❌ list milestones:", err)
		return nil, nil
	}
	var out []render.Option
	current := map[int]int{}
	for _, m := range milestones {
		if m.ID == 0 {
			continue
		}
		out = append(out, render.Option{Value: strconv.Itoa(m.ID), Label: m.Project + " / " + m.Title + " (due " + longDate(m.Due) + ")"})
		for _, id := range m.TaskIDs {
			current[id] = m.ID
		}
	}
	return out, current
}

// chosenMilestone reads the task form's milestone. sent is false when the
// form didn't offer one, so an edit leaves the task where it is.
func (h *TasksHandler) chosenMilestone(r *http.Request, form *render.TaskForm, errs map[string]string) (id int, sent bool) {
	if _, sent = r.PostForm["milestone"]; !sent {
		return 0, false
	}
	form.MilestoneID = r.PostForm.Get("milestone")
	if form.MilestoneID == "" {
		return 0, true
	}
	choices, _ := h.milestoneChoices(r)
	if !slices.ContainsFunc(choices, func(o render.Option) bool { return o.Value == form.MilestoneID }) {
		errs["milestone"] = "Choose a milestone from the list."
		return 0, true
	}
	id, _ = strconv.Atoi(form.MilestoneID)
	return id, true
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
	valid := func(s string) bool { return s != "" && utf8.RuneCountInString(s) <= 100 }
	titles, titlesOK := taskLines(f.Get("tasks"))
	jump := 0 // the milestone to come back to
	isDate := func(s string) bool { _, err := time.Parse(time.DateOnly, s); return err == nil }
	switch f.Get("action") {
	case "move":
		id, err := strconv.Atoi(f.Get("destination"))
		if err == nil && id >= 0 && len(ids) > 0 && store.MoveTasks(r.Context(), ws, ids, id) == nil {
			msg, key = "project_moved", "msg"
		}
	case "milestone":
		m := domain.TaskMilestone{Title: strings.TrimSpace(f.Get("milestone")), Project: strings.TrimSpace(f.Get("project")), Due: f.Get("due"), Target: f.Get("target"), NewTasks: titles, CreatedBy: acct.User.ID}
		if m.Target == "" {
			m.Target = m.Due
		}
		id, e := strconv.Atoi(f.Get("project_id"))
		m.ProjectID = id
		if e == nil && id >= 0 && titlesOK && valid(m.Title) && isDate(m.Due) && (id > 0 || (valid(m.Project) && isDate(m.Target) && m.Target >= m.Due)) {
			if saved, err := store.AddMilestone(r.Context(), ws, m); err == nil {
				msg, key, jump = "milestone_saved", "msg", saved
			}
		}
	case "add_tasks":
		msg = "project_tasks_invalid"
		id, err := strconv.Atoi(f.Get("milestone_id"))
		if err == nil && id > 0 && titlesOK && len(titles) > 0 && store.AddTasks(r.Context(), ws, id, acct.User.ID, titles) == nil {
			msg, key, jump = "project_tasks_added", "msg", id
		}
	case "edit_project":
		id, err := strconv.Atoi(f.Get("project_id"))
		title, target := strings.TrimSpace(f.Get("project")), f.Get("target")
		if err == nil && id > 0 && valid(title) && isDate(target) && store.EditProject(r.Context(), ws, id, title, target) == nil {
			msg, key = "project_updated", "msg"
		}
	case "edit_milestone":
		id, err := strconv.Atoi(f.Get("milestone_id"))
		project, perr := strconv.Atoi(f.Get("project_id"))
		m := domain.TaskMilestone{ID: id, ProjectID: project, Title: strings.TrimSpace(f.Get("milestone")), Due: f.Get("due")}
		if err == nil && perr == nil && id > 0 && project > 0 && valid(m.Title) && isDate(m.Due) && store.EditMilestone(r.Context(), ws, m) == nil {
			msg, key = "milestone_updated", "msg"
		}
	}
	to := withParam(next, key, msg, 0)
	if jump > 0 {
		to += "#milestone-" + strconv.Itoa(jump)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// taskLinesMax is how many to-dos one project form adds.
const taskLinesMax = 50

// taskLines reads to-dos typed one per line, without list bullets. ok is
// false when there are too many or one is too long.
func taskLines(s string) (titles []string, ok bool) {
	for _, line := range strings.Split(s, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		for _, bullet := range []string{"- ", "* ", "• "} {
			line = strings.TrimPrefix(line, bullet)
		}
		if line == "" {
			continue
		}
		if utf8.RuneCountInString(line) > services.TaskTitleMax || len(titles) == taskLinesMax {
			return nil, false
		}
		titles = append(titles, line)
	}
	return titles, true
}
