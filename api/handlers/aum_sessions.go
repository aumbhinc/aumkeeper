package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"

	"aumkeeper/internal/aum"
	"aumkeeper/internal/render"
)

// AumSessionLister is what the sessions page needs from the objective
// engine (*aum.Engine).
type AumSessionLister interface {
	List(ctx context.Context, actor aum.Actor, f aum.ListFilter) ([]aum.Session, error)
	Status(ctx context.Context, actor aum.Actor, id int64) (aum.Objective, []aum.Task, error)
}

// AumSessionNotices is what the sessions page needs to show and clear the
// sidebar badge (#954): *aum.PGNotices. Optional.
type AumSessionNotices interface {
	Unseen(ctx context.Context, workspaceID, userID int) (map[int64]bool, error)
	Seen(ctx context.Context, workspaceID, userID int, objectiveID int64) error
}

// AumSessionsHandler serves GET /aum/sessions (#950): a person's Aum
// sessions in a sidebar, newest first, with search and a status filter, and
// the session they opened (?open=<id>). It reads through the engine, so who
// sees what is the engine's rule: an owner or admin sees the business's
// sessions, anyone else their own.
type AumSessionsHandler struct {
	Renderer *render.Renderer
	Sessions AumSessionLister
	// Notices drives the "new" badge; nil shows none.
	Notices AumSessionNotices
}

var sessionFilters = []render.AumSessionFilter{
	{Value: "", Label: "All"},
	{Value: aum.SessionBlocked, Label: "Needs approval"},
	{Value: aum.ObjectiveRunning, Label: "Working"},
	{Value: aum.ObjectiveSucceeded, Label: "Done"},
	{Value: aum.ObjectiveFailed, Label: "Failed"},
	{Value: aum.ObjectiveCancelled, Label: "Stopped"},
}

// sessionStateLabel is what a session's state is called on the page.
func sessionStateLabel(state string) string {
	for _, f := range sessionFilters {
		if f.Value == state && state != "" {
			return f.Label
		}
	}
	return state
}

// stepStateLabel is what a step's state is called on the page. Only a step
// the engine finished says "Done"; nothing is shown as done before that.
func stepStateLabel(state string) string {
	switch state {
	case aum.TaskPending:
		return "Waiting"
	case aum.TaskRunning:
		return "Working"
	case aum.TaskAwaitingApproval:
		return "Needs approval"
	case aum.TaskSucceeded:
		return "Done"
	case aum.TaskFailed:
		return "Failed"
	case aum.TaskSkipped:
		return "Skipped"
	case aum.TaskCancelled:
		return "Stopped"
	}
	return state
}

func sessionState(o aum.Objective, blocked bool) string {
	if o.Status == aum.ObjectiveRunning && blocked {
		return aum.SessionBlocked
	}
	return o.Status
}

func (h *AumSessionsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	actor := aum.Actor{WorkspaceID: acct.Workspace.ID, UserID: acct.User.ID, Role: acct.Role}
	data := &render.RenderData{Title: "Aum sessions", Description: "Your Aum sessions and how each is going",
		Page: "aum_sessions", Account: accountBar(acct)}
	v := &data.AumSessions
	q := r.URL.Query()
	v.Status, v.Query = q.Get("status"), q.Get("q")
	v.AllOfBusiness = acct.CanManageTeam()
	known := false
	for _, f := range sessionFilters {
		f.Current = f.Value == v.Status
		known = known || f.Current
		v.Filters = append(v.Filters, f)
	}
	filter := aum.ListFilter{Status: v.Status, Query: v.Query}
	if !known {
		v.Error, filter.Status, v.Status = "That filter isn't available, so all sessions are shown.", "", ""
		v.Filters[0].Current = true
	}
	if b, err := strconv.ParseInt(q.Get("before"), 10, 64); err == nil && b > 0 {
		filter.Before = b
	}
	openID, _ := strconv.ParseInt(q.Get("open"), 10, 64)

	var unseen map[int64]bool
	if h.Notices != nil {
		var nerr error
		if unseen, nerr = h.Notices.Unseen(r.Context(), actor.WorkspaceID, actor.UserID); nerr != nil {
			log.Printf("⚠️ aum session notices: %v", nerr)
		}
	}
	rows, err := h.Sessions.List(r.Context(), actor, filter)
	var pe *aum.PlanError
	switch {
	case errors.As(err, &pe):
		v.Error = pe.Message
	case errors.Is(err, aum.ErrDenied):
		http.Error(w, "Your account cannot see Aum sessions here.", http.StatusForbidden)
		return
	case err != nil:
		log.Printf("⚠️ aum sessions: %v", err)
		v.Unavailable = true
	}
	for _, s := range rows {
		state := sessionState(s.Objective, s.Blocked)
		v.Sessions = append(v.Sessions, render.AumSessionRow{ID: s.ID, Title: s.Title, State: state,
			StateLabel: sessionStateLabel(state), StepsDone: s.StepsDone, StepsTotal: s.StepsTotal,
			Created: s.CreatedAt, Current: s.ID == openID, New: unseen[s.ID] && s.ID != openID})
	}
	v.Unseen = len(unseen)
	if len(rows) == aum.DefaultListLimit {
		v.NextBefore = rows[len(rows)-1].ID
	}

	status := http.StatusOK
	if openID > 0 && !v.Unavailable {
		obj, tasks, err := h.Sessions.Status(r.Context(), actor, openID)
		switch {
		case errors.Is(err, aum.ErrNotFound), errors.Is(err, aum.ErrDenied):
			// Another person's or another business's session looks the
			// same as one that does not exist.
			status = http.StatusNotFound
			v.Error = "That session isn't available."
		case err != nil:
			log.Printf("⚠️ aum session %d: %v", openID, err)
			v.Unavailable = true
		default:
			blocked := false
			d := &render.AumSessionDetail{Finished: obj.FinishedAt}
			for _, t := range tasks {
				blocked = blocked || t.Status == aum.TaskAwaitingApproval
				d.Steps = append(d.Steps, render.AumSessionStep{Ref: t.Ref, Tool: t.Tool, Approval: t.Tool == "",
					State: t.Status, StateLabel: stepStateLabel(t.Status), Error: t.Error, Attempts: t.Attempts})
				if t.Status == aum.TaskSucceeded {
					d.StepsDone++
				}
			}
			state := sessionState(obj, blocked)
			d.ID, d.Title, d.State, d.StateLabel = obj.ID, obj.Title, state, sessionStateLabel(state)
			d.StepsTotal, d.Created, d.Current = len(tasks), obj.CreatedAt, true
			v.Open = d
			// Opening a session is seeing what it has to say.
			if unseen[openID] && h.Notices != nil {
				if nerr := h.Notices.Seen(r.Context(), actor.WorkspaceID, actor.UserID, openID); nerr != nil {
					log.Printf("⚠️ aum session notices: %v", nerr)
				} else {
					v.Unseen--
				}
			}
		}
	}
	h.Renderer.RenderStatus(w, status, "aum_sessions", data)
}
