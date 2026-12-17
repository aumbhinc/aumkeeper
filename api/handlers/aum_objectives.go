package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"strconv"

	"aumkeeper/internal/aum"
)

// AumObjectivesHandler serves Aum's multi-step objectives (#641):
//
//	GET  /assistant/objectives                              list sessions: ?status=&q=&before=&limit= (#949)
//	POST /assistant/objectives                              submit a plan, once per Idempotency-Key
//	GET  /assistant/objectives/summary                      completed, interventions and time (owner, admin)
//	GET  /assistant/objectives/{id}                         the objective and each step's state and result
//	GET  /assistant/objectives/{id}/trail                   the audit trail
//	POST /assistant/objectives/{id}/cancel                  stop it
//	POST /assistant/objectives/{id}/pause                   hold it: no new step starts, running steps finish
//	POST /assistant/objectives/{id}/resume                  carry on from where it stopped
//	POST /assistant/objectives/{id}/steps/{ref}/{decision}  approve or reject a waiting step
//
// The business and the person come from the session. Steps run through the
// same executor as /assistant/tools, so every step has its own durable,
// idempotent record there.
type AumObjectivesHandler struct {
	Engine *aum.Engine
}

type objectiveReply struct {
	Objective aum.Objective `json:"objective"`
	Tasks     []aum.Task    `json:"tasks"`
	// Replayed is true when the same Idempotency-Key had already created
	// this objective.
	Replayed bool   `json:"replayed,omitempty"`
	Note     string `json:"note,omitempty"`
}

// ServeSubmit stores a plan and starts it.
func (h *AumObjectivesHandler) ServeSubmit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor, ok := toolActor(w, r)
	if !ok {
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeToolError(w, http.StatusUnsupportedMediaType, "Send the plan as JSON.", false)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	if err != nil {
		writeToolError(w, http.StatusRequestEntityTooLarge, "That plan is too large.", false)
		return
	}
	var plan aum.Plan
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&plan); err != nil || dec.More() {
		writeToolError(w, http.StatusBadRequest, "That plan was not in the expected form.", false)
		return
	}
	obj, tasks, created, err := h.Engine.Submit(r.Context(), actor, r.Header.Get("Idempotency-Key"), plan)
	if err != nil {
		h.fail(w, err)
		return
	}
	status := http.StatusAccepted
	if !created {
		status = http.StatusOK
	}
	writeJSON(w, status, objectiveReply{Objective: obj, Tasks: tasks, Replayed: !created})
}

// ServeObjective returns, cancels or decides on one objective.
func (h *AumObjectivesHandler) ServeObjective(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor, ok := toolActor(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeToolError(w, http.StatusNotFound, "That is not available.", false)
		return
	}
	ctx := r.Context()
	switch {
	case r.Method == http.MethodGet && r.PathValue("action") == "":
		obj, tasks, err := h.Engine.Status(ctx, actor, id)
		if err != nil {
			h.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, objectiveReply{Objective: obj, Tasks: tasks})
	case r.Method == http.MethodGet && r.PathValue("action") == "trail":
		trail, err := h.Engine.Trail(ctx, actor, id)
		if err != nil {
			h.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"events": trail})
	case r.Method == http.MethodPost && r.PathValue("action") == "cancel":
		obj, tasks, err := h.Engine.Cancel(ctx, actor, id)
		if err != nil {
			h.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, objectiveReply{Objective: obj, Tasks: tasks,
			Note: "Stopped. A step already underway cannot be recalled: a draft it saved may still be there, and nothing is recorded until a person confirms it."})
	case r.Method == http.MethodPost && r.PathValue("action") == "pause":
		obj, tasks, err := h.Engine.Pause(ctx, actor, id)
		if err != nil {
			h.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, objectiveReply{Objective: obj, Tasks: tasks,
			Note: "Paused. Steps already underway will finish; nothing new starts until you resume."})
	case r.Method == http.MethodPost && r.PathValue("action") == "resume":
		obj, tasks, err := h.Engine.Resume(ctx, actor, id)
		if err != nil {
			h.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, objectiveReply{Objective: obj, Tasks: tasks})
	default:
		http.NotFound(w, r)
	}
}

// ServeDecision approves or rejects a step that waits for a person.
func (h *AumObjectivesHandler) ServeDecision(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor, ok := toolActor(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	decision := r.PathValue("decision")
	if err != nil || id <= 0 || (decision != "approve" && decision != "reject") {
		writeToolError(w, http.StatusNotFound, "That is not available.", false)
		return
	}
	task, err := h.Engine.Decide(r.Context(), actor, id, r.PathValue("ref"), decision == "approve")
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": task})
}

// sessionList is the reply to GET /assistant/objectives. NextBefore, when
// set, is the before= value for the next page.
type sessionList struct {
	Sessions   []aum.Session `json:"sessions"`
	NextBefore int64         `json:"next_before,omitempty"`
}

// ServeList lists the sessions the person may see: all of the business's
// for an owner or admin, their own for anyone else (#949).
func (h *AumObjectivesHandler) ServeList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor, ok := toolActor(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := aum.ListFilter{Status: q.Get("status"), Query: q.Get("q")}
	if v := q.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeToolError(w, http.StatusBadRequest, "That page marker is not valid.", false)
			return
		}
		f.Before = n
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeToolError(w, http.StatusBadRequest, "Ask for at least one session.", false)
			return
		}
		f.Limit = n
	}
	rows, err := h.Engine.List(r.Context(), actor, f)
	if err != nil {
		h.fail(w, err)
		return
	}
	out := sessionList{Sessions: rows}
	if out.Sessions == nil {
		out.Sessions = []aum.Session{}
	}
	limit := f.Limit
	if limit == 0 {
		limit = aum.DefaultListLimit
	}
	if limit > aum.MaxListLimit {
		limit = aum.MaxListLimit
	}
	if len(rows) == limit {
		out.NextBefore = rows[len(rows)-1].ID
	}
	writeJSON(w, http.StatusOK, out)
}

// ServeSummary reports how objectives are doing, for an owner or admin.
func (h *AumObjectivesHandler) ServeSummary(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor, ok := toolActor(w, r)
	if !ok {
		return
	}
	st, err := h.Engine.Summary(r.Context(), actor)
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (h *AumObjectivesHandler) fail(w http.ResponseWriter, err error) {
	var pe *aum.PlanError
	switch {
	case errors.As(err, &pe):
		writeToolError(w, http.StatusBadRequest, pe.Message, false)
	case errors.Is(err, aum.ErrNotFound):
		writeToolError(w, http.StatusNotFound, "That is not available.", false)
	case errors.Is(err, aum.ErrDenied):
		writeToolError(w, http.StatusForbidden, "Your account cannot do that here.", false)
	case errors.Is(err, aum.ErrBadKey):
		writeToolError(w, http.StatusBadRequest, "Send an Idempotency-Key header of 8 to 100 characters.", false)
	case errors.Is(err, aum.ErrKeyReused):
		writeToolError(w, http.StatusConflict, "That Idempotency-Key was already used for a different objective.", false)
	case errors.Is(err, aum.ErrFinished):
		writeToolError(w, http.StatusConflict, "That session has already finished.", false)
	case errors.Is(err, aum.ErrNotAwaiting):
		writeToolError(w, http.StatusConflict, "That step is not waiting for approval.", false)
	default:
		log.Printf("⚠️ aum objectives: %v", err)
		writeToolError(w, http.StatusServiceUnavailable, "That didn't go through. Nothing was confirmed; try again.", true)
	}
}
