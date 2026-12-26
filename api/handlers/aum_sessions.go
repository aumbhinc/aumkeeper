package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// AumSessionLister is what the sessions page needs from the objective
// engine (*aum.Engine).
type AumSessionLister interface {
	List(ctx context.Context, actor aum.Actor, f aum.ListFilter) ([]aum.Session, error)
	Status(ctx context.Context, actor aum.Actor, id int64) (aum.Objective, []aum.Task, error)
	Trail(ctx context.Context, actor aum.Actor, id int64) ([]aum.Event, error)
	Cancel(ctx context.Context, actor aum.Actor, id int64) (aum.Objective, []aum.Task, error)
	Decide(ctx context.Context, actor aum.Actor, id int64, ref string, approve bool) (aum.Task, error)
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
	// Start plans a job from plain words and starts it as a session under
	// key (Engine.StartFromWords with the planner, #969). Nil hides the
	// new-session form.
	Start func(ctx context.Context, actor aum.Actor, key, job string) (aum.Objective, error)
}

// newSessionKey is the idempotency key a new-session form carries, so a
// double submit cannot start two sessions.
func newSessionKey() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "session-" + hex.EncodeToString(b)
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
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost:
		h.ServeStart(w, r)
		return
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	h.page(w, r, acct, http.StatusOK, "", "")
}

// page renders the sessions page. job and jobErr refill the new-session
// form after a job could not be started.
func (h *AumSessionsHandler) page(w http.ResponseWriter, r *http.Request, acct domain.Account, status int, job, jobErr string) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor := aum.Actor{WorkspaceID: acct.Workspace.ID, UserID: acct.User.ID, Role: acct.Role, Business: businessOf(acct)}
	data := &render.RenderData{Title: "Aum sessions", Description: "Your Aum sessions and how each is going",
		Page: "aum_sessions", Account: accountBar(acct)}
	v := &data.AumSessions
	q := r.URL.Query()
	v.Status, v.Query = q.Get("status"), q.Get("q")
	if h.Start != nil {
		v.New = &render.AumNewSession{Key: newSessionKey(), Job: job, Error: jobErr, MaxLength: aum.MaxJob}
	}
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
	switch q.Get("done") {
	case "cancelled":
		v.Notice = "Session stopped. Steps that were already running finish their current attempt, and nothing new starts."
	case "approved":
		v.Notice = "Approved. The session carries on."
	case "rejected":
		v.Notice = "Rejected. Steps that needed this approval won't run."
	case "started":
		v.Notice = "Session started. Aum works on it in the background, so you can leave this page and come back."
	case "again":
		v.Notice = "That job was already sent, so no second session was started."
	case "planning":
		v.Notice = "Aum is still planning that job. Refresh in a moment to see it; if it isn't listed, send it again."
	}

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
	loc := businessLocation(r)
	for _, s := range rows {
		state := sessionState(s.Objective, s.Blocked)
		v.Sessions = append(v.Sessions, render.AumSessionRow{ID: s.ID, Title: s.Title, State: state,
			StateLabel: sessionStateLabel(state), StepsDone: s.StepsDone, StepsTotal: s.StepsTotal,
			Created: s.CreatedAt.In(loc), Current: s.ID == openID, New: unseen[s.ID] && s.ID != openID})
	}
	v.Unseen = len(unseen)
	if len(rows) == aum.DefaultListLimit {
		v.NextBefore = rows[len(rows)-1].ID
	}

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
			d := &render.AumSessionDetail{}
			if obj.FinishedAt != nil {
				finished := obj.FinishedAt.In(loc)
				d.Finished = &finished
			}
			sort.SliceStable(tasks, func(i, j int) bool { return tasks[i].Seq < tasks[j].Seq })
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
			d.StepsTotal, d.Created, d.Current = len(tasks), obj.CreatedAt.In(loc), true
			d.Live = obj.Status == aum.ObjectiveRunning
			d.Signature = SessionSignature(obj.Status, tasks)
			if events, err := h.Sessions.Trail(r.Context(), actor, openID); err != nil {
				log.Printf("⚠️ aum session %d trail: %v", openID, err)
				d.TrailUnavailable = true
			} else {
				for _, e := range events {
					d.Trail = append(d.Trail, render.AumSessionEvent{At: e.CreatedAt.In(loc), Step: e.TaskRef,
						Label: eventLabel(e.Event), Detail: e.Detail, ByPerson: e.ActorID != 0})
				}
			}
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

// SessionSignature sums up a session's state so the page's script can tell
// when it changed: the objective's status and each step's, by plan order.
// The script builds the same string from GET /assistant/objectives/{id}.
func SessionSignature(status string, tasks []aum.Task) string {
	parts := make([]string, 0, len(tasks))
	for _, t := range tasks {
		parts = append(parts, t.Ref+"="+t.Status)
	}
	sort.Strings(parts)
	return status + ";" + strings.Join(parts, ",")
}

// eventLabel is what an audit trail entry is called on the page.
func eventLabel(kind string) string {
	switch kind {
	case "created":
		return "Session started"
	case "dispatched":
		return "Step started"
	case "succeeded":
		return "Step finished"
	case "retry_scheduled":
		return "Step will be retried"
	case "failed":
		return "Step failed"
	case "skipped":
		return "Step skipped"
	case "recovered":
		return "Step picked up again after a restart"
	case "released":
		return "Step released"
	case "awaiting_approval":
		return "Waiting for approval"
	case "approved":
		return "Approved"
	case "rejected":
		return "Rejected"
	case "cancelled":
		return "Session stopped"
	case "late_result":
		return "A late result was ignored"
	case "objective_succeeded":
		return "Session finished"
	case "objective_failed":
		return "Session failed"
	}
	return kind
}

// ServeAction handles the buttons on an open session (#951):
//
//	POST /aum/sessions/{id}/cancel
//	POST /aum/sessions/{id}/steps/{ref}/approve (or reject)
//
// It acts through the engine, which allows the person who started the
// session or an owner or admin, and answers anyone else as if the session
// did not exist. On success it goes back to the session.
func (h *AumSessionsHandler) ServeAction(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() {
		http.Error(w, "Your account cannot do that here.", http.StatusForbidden)
		return
	}
	actor := aum.Actor{WorkspaceID: acct.Workspace.ID, UserID: acct.User.ID, Role: acct.Role, Business: businessOf(acct)}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	var done string
	switch decision := r.PathValue("decision"); {
	case r.PathValue("ref") == "" && strings.HasSuffix(r.URL.Path, "/cancel"):
		_, _, err = h.Sessions.Cancel(r.Context(), actor, id)
		done = "cancelled"
	case decision == "approve" || decision == "reject":
		_, err = h.Sessions.Decide(r.Context(), actor, id, r.PathValue("ref"), decision == "approve")
		done = map[string]string{"approve": "approved", "reject": "rejected"}[decision]
	default:
		http.NotFound(w, r)
		return
	}
	switch {
	case err == nil:
	case errors.Is(err, aum.ErrNotFound), errors.Is(err, aum.ErrDenied):
		http.Error(w, "That session isn't available.", http.StatusNotFound)
		return
	case errors.Is(err, aum.ErrNotAwaiting):
		http.Error(w, "That step is no longer waiting for approval. Go back and refresh to see where it stands.", http.StatusConflict)
		return
	default:
		log.Printf("⚠️ aum session %d action: %v", id, err)
		http.Error(w, "That didn't go through. Nothing was changed; try again.", http.StatusServiceUnavailable)
		return
	}
	back := url.Values{"open": {fmt.Sprint(id)}, "done": {done}}
	http.Redirect(w, r, "/aum/sessions?"+back.Encode(), http.StatusSeeOther)
}

// ServeStart handles POST /aum/sessions (#969): the person's words become a
// plan and a session, through the planner and the objective engine. A job
// Aum cannot do yet starts nothing and comes back with the words kept.
func (h *AumSessionsHandler) ServeStart(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() {
		http.Error(w, "Your account cannot do that here.", http.StatusForbidden)
		return
	}
	if h.Start == nil {
		http.Error(w, "Aum sessions can't be started on this server.", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	job, key := r.PostFormValue("job"), r.PostFormValue("key")
	actor := aum.Actor{WorkspaceID: acct.Workspace.ID, UserID: acct.User.ID, Role: acct.Role, Business: businessOf(acct)}
	allowSlowModel(w, planWait)
	ctx, cancel := context.WithTimeout(r.Context(), planWait)
	defer cancel()
	obj, err := h.Start(ctx, actor, key, job)
	var pe *aum.PlanError
	switch {
	case err == nil:
		http.Redirect(w, r, fmt.Sprintf("/aum/sessions?open=%d&done=started", obj.ID), http.StatusSeeOther)
	case errors.As(err, &pe):
		h.page(w, r, acct, http.StatusUnprocessableEntity, job, pe.Message)
	case errors.Is(err, aum.ErrKeyReused):
		http.Redirect(w, r, "/aum/sessions?done=again", http.StatusSeeOther)
	case errors.Is(err, aum.ErrInProgress):
		http.Redirect(w, r, "/aum/sessions?done=planning", http.StatusSeeOther)
	case errors.Is(err, aum.ErrBadKey):
		h.page(w, r, acct, http.StatusBadRequest, job, "The form expired. Send the job again.")
	case errors.Is(err, aum.ErrDenied):
		http.Error(w, "Your account cannot start Aum sessions here.", http.StatusForbidden)
	case errors.Is(err, aum.ErrNoPlanner):
		h.page(w, r, acct, http.StatusServiceUnavailable, job, "Aum can't plan new sessions on this server yet.")
	default:
		log.Printf("⚠️ aum session start (workspace %d): %v", acct.Workspace.ID, err)
		h.page(w, r, acct, http.StatusServiceUnavailable, job, "Aum couldn't plan that right now. Nothing was started; try again in a moment.")
	}
}
