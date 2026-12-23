package handlers

import (
	"errors"
	"io"
	"log"
	"mime"
	"net/http"

	"aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
)

// AumToolsHandler serves Aum's typed tools over HTTP (#641):
//
//	POST /assistant/tools/{tool}             run a tool once per Idempotency-Key
//	GET  /assistant/executions/{key}         the stored state of a request
//	POST /assistant/executions/{key}/cancel  stop a running request
//
// The business and the person come from the session. Everything else, the
// membership recheck, the idempotency record and the verification, is the
// executor's.
type AumToolsHandler struct {
	Exec *aum.Executor
}

// ServeRun runs one tool. The body is the tool's JSON input.
func (h *AumToolsHandler) ServeRun(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor, ok := toolActor(w, r)
	if !ok {
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeToolError(w, http.StatusUnsupportedMediaType, "Send the input as JSON.", false)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, aum.MaxInput+1))
	if err != nil {
		writeToolError(w, http.StatusRequestEntityTooLarge, "That request is too large.", false)
		return
	}
	res, err := h.Exec.Execute(r.Context(), actor, r.PathValue("tool"), r.Header.Get("Idempotency-Key"), body)
	h.reply(w, res, err)
}

// ServeExecution returns or cancels a request by its key.
func (h *AumToolsHandler) ServeExecution(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor, ok := toolActor(w, r)
	if !ok {
		return
	}
	var (
		res aum.Result
		err error
	)
	switch {
	case r.Method == http.MethodGet && r.PathValue("action") == "":
		res, err = h.Exec.Status(r.Context(), actor, r.PathValue("key"))
	case r.Method == http.MethodPost && r.PathValue("action") == "cancel":
		res, err = h.Exec.Cancel(r.Context(), actor, r.PathValue("key"))
	default:
		http.NotFound(w, r)
		return
	}
	if err == nil && r.Method == http.MethodPost {
		// Cancelling marks the request; it cannot recall work already
		// started. Say so rather than imply nothing was saved.
		writeJSON(w, http.StatusOK, struct {
			aum.Result
			Note string `json:"note,omitempty"`
		}{res, cancelNote(res)})
		return
	}
	h.reply(w, res, err)
}

func cancelNote(res aum.Result) string {
	if res.Status != aum.StatusCancelled {
		return ""
	}
	return "Marked cancelled. If the request had already started, a draft may still have been saved; check your drafts before relying on this. Nothing is recorded until a person confirms."
}

func toolActor(w http.ResponseWriter, r *http.Request) (aum.Actor, bool) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() {
		writeToolError(w, http.StatusForbidden, "Your account cannot do that here.", false)
		return aum.Actor{}, false
	}
	return aum.Actor{WorkspaceID: acct.Workspace.ID, UserID: acct.User.ID, Role: acct.Role, Business: businessOf(acct)}, true
}

func (h *AumToolsHandler) reply(w http.ResponseWriter, res aum.Result, err error) {
	switch {
	case err == nil:
		status := http.StatusOK
		if res.Status == aum.StatusRunning {
			status = http.StatusAccepted
		}
		writeJSON(w, status, res)
	case errors.Is(err, aum.ErrUnknownTool), errors.Is(err, aum.ErrNotFound):
		writeToolError(w, http.StatusNotFound, "That is not available.", false)
	case errors.Is(err, aum.ErrNotEntitled):
		writeToolError(w, http.StatusPaymentRequired, featureNeedsPlan(domain.FeatureAum), false)
	case errors.Is(err, aum.ErrDenied):
		writeToolError(w, http.StatusForbidden, "Your account cannot do that here.", false)
	case errors.Is(err, aum.ErrBadInput), errors.Is(err, aum.ErrBadKey):
		writeToolError(w, http.StatusBadRequest, "That request was not readable. Check the input and the Idempotency-Key header (8 to 128 characters).", false)
	case errors.Is(err, aum.ErrKeyReused):
		writeToolError(w, http.StatusConflict, "That Idempotency-Key was already used for a different request.", false)
	case errors.Is(err, aum.ErrInProgress):
		writeToolError(w, http.StatusConflict, "That request is still running. Check it again in a moment.", true)
	default:
		log.Printf("⚠️ aum tools: %v", err)
		writeToolError(w, http.StatusServiceUnavailable, "That didn't go through. Nothing was confirmed; try again.", true)
	}
}

func writeToolError(w http.ResponseWriter, status int, msg string, retry bool) {
	writeJSON(w, status, map[string]any{"error": msg, "retry": retry})
}
