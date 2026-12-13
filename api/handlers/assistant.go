package handlers

import (
	"encoding/json"
	"mime"
	"net/http"

	"aumkeeper/internal/assistant"
)

// AssistantHandler serves the command bar's server contract (#565):
//
//	POST /assistant/command   {"text": "...", "invoice_text": "..."}  → assistant.Result
//
// The business and role come from the session, never from the body. The
// answer is a draft to review, a read-only query, a question back or an
// error; nothing is saved here.
type AssistantHandler struct {
	Router *assistant.Router
}

// NewAssistantHandler returns the command handler.
func NewAssistantHandler(rt *assistant.Router) *AssistantHandler {
	return &AssistantHandler{Router: rt}
}

// maxCommandBody bounds the request body: the longest allowed command and
// invoice text, as UTF-8, plus JSON overhead.
const maxCommandBody = 4*(assistant.MaxCommandRunes+assistant.MaxInvoiceRunes) + 1024

func (h *AssistantHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeAssistant(w, http.StatusMethodNotAllowed, assistant.Result{Kind: assistant.KindError, Message: "Use POST."})
		return
	}
	acct, ok := AccountFrom(r.Context())
	// Store devices signed in with a PIN don't get the assistant.
	if !ok || acct.Workspace == nil || acct.IsStore() {
		writeAssistant(w, http.StatusForbidden, assistant.Result{Kind: assistant.KindDenied, Message: "Your account cannot do that here."})
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeAssistant(w, http.StatusUnsupportedMediaType, assistant.Result{Kind: assistant.KindError, Message: "Send the command as JSON."})
		return
	}
	var cmd assistant.Command
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCommandBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cmd); err != nil || dec.More() {
		writeAssistant(w, http.StatusBadRequest, assistant.Result{Kind: assistant.KindError, Message: "That request was not readable. Try again."})
		return
	}

	actor := assistant.Actor{WorkspaceID: acct.Workspace.ID, UserID: acct.User.ID, Role: acct.Role}
	res := h.Router.Route(r.Context(), actor, cmd)
	status := http.StatusOK
	if res.Kind == assistant.KindDenied {
		status = http.StatusForbidden
	}
	writeAssistant(w, status, res)
}

func writeAssistant(w http.ResponseWriter, status int, res assistant.Result) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(res)
}
