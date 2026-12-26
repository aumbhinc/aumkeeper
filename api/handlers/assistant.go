package handlers

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"mime"
	"net/http"
	"strconv"
	"time"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/services"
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
	// Drafts stores sale drafts for review (#569). Nil returns them unsaved.
	Drafts *services.SaleDrafts
	// Exec, when set, saves a proposed sale through the record_sale tool,
	// so every draft Aum makes leaves a durable, verified execution record
	// (#641). Drafts is still used for review, edit and confirm.
	Exec *aum.Executor
}

// assistantReply is a Result plus, for a saved sale draft, its review.
type assistantReply struct {
	assistant.Result
	Draft *services.SalePreview `json:"draft,omitempty"`
	// Execution is the durable record of saving the draft, when it was
	// saved through the executor.
	Execution *aum.Result `json:"execution,omitempty"`
}

// businessOf is the session business's country and currency for Aum.
func businessOf(acct domain.Account) assistant.Business {
	return assistant.Business{Country: acct.Workspace.Country, Currency: acct.Workspace.Currency}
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

	allowSlowModel(w, h.Router.Timeout)
	actor := assistant.Actor{WorkspaceID: acct.Workspace.ID, UserID: acct.User.ID, Role: acct.Role, Business: businessOf(acct)}
	route := h.Router.Route
	if h.Exec != nil {
		// Invoice and profit answers come back as a tool call, so they run
		// through the executor like a sale draft does.
		route = h.Router.RouteProposal
	}
	var res assistant.Result
	if key := r.Header.Get("Idempotency-Key"); key != "" && h.Exec != nil {
		res = h.routeOnce(r.Context(), actor, key, cmd, route)
	} else {
		res = route(r.Context(), actor, cmd)
	}
	status := http.StatusOK
	if res.Kind == assistant.KindDenied {
		status = http.StatusForbidden
	}
	reply := assistantReply{Result: res}
	if res.Call != nil && h.Exec != nil {
		h.runCommandTool(r, actor, res.Call, &reply)
		if reply.Kind == assistant.KindDenied {
			status = http.StatusForbidden
		}
	} else if res.Kind == assistant.KindSaleDraft && res.Sale != nil && h.Exec != nil {
		h.saveThroughExecutor(r, actor, res.Sale, &reply)
	} else if res.Kind == assistant.KindSaleDraft && res.Sale != nil && h.Drafts != nil {
		pv, err := h.Drafts.Save(r.Context(), acct.Workspace.ID, acct.User, *res.Sale)
		if err != nil {
			log.Printf("⚠️ assistant: save draft (workspace %d): %v", acct.Workspace.ID, err)
			reply.Result = assistant.Result{Kind: assistant.KindError, Retry: true, Message: "Could not keep that draft. Try again."}
		} else {
			reply.Draft = &pv
			reply.Message = "Check this sale, fix anything, then confirm. Nothing is recorded until you do."
		}
	}
	writeJSON(w, status, reply)
}

// routedCommand is a router answer as kept for a repeat of the command. The
// input is a string so it comes back byte for byte: the tool it names is run
// under the same key, which refuses a different input.
type routedCommand struct {
	Result assistant.Result `json:"result"`
	Tool   string           `json:"tool,omitempty"`
	Input  string           `json:"input,omitempty"`
}

// inProgressWait is how long the bar holds Send when the same command is
// still being worked on.
const inProgressWait = 5

// routeOnce asks route once for the person's Idempotency-Key, so a command
// sent again does not pay for the model again (#1577). The answer is kept
// before anything runs on it. An error or refusal is not kept: the same key
// asks again.
func (h *AssistantHandler) routeOnce(ctx context.Context, actor assistant.Actor, key string, cmd assistant.Command,
	route func(context.Context, assistant.Actor, assistant.Command) assistant.Result) assistant.Result {
	fail := func(retry bool, msg string) assistant.Result {
		return assistant.Result{Kind: assistant.KindError, Retry: retry, Message: msg}
	}
	words, _ := json.Marshal(cmd)
	sum := sha256.Sum256(words)
	input, _ := json.Marshal(map[string]string{"command_sha256": hex.EncodeToString(sum[:])})
	timeout := h.Router.Timeout
	if timeout <= 0 {
		timeout = assistant.DefaultTimeout
	}
	var asked *assistant.Result
	// The lease outlasts the router's own model timeout.
	ex, err := h.Exec.OnceCommand(ctx, actor, key, input, timeout+10*time.Second,
		func(ctx context.Context) (json.RawMessage, error) {
			res := route(ctx, actor, cmd)
			asked = &res
			if res.Kind == assistant.KindError || res.Kind == assistant.KindDenied {
				return nil, &aum.Failure{Message: res.Message}
			}
			kept := routedCommand{Result: res}
			if res.Call != nil {
				kept.Tool, kept.Input = res.Call.Name, string(res.Call.Input)
			}
			return json.Marshal(kept)
		})
	switch {
	case asked != nil:
		return *asked
	case errors.Is(err, aum.ErrInProgress):
		res := fail(true, "Aum is still working on that. Try again in a few seconds.")
		res.RetryAfter = inProgressWait
		return res
	case errors.Is(err, aum.ErrKeyReused), errors.Is(err, aum.ErrBadKey):
		return fail(false, "That request code can't be used. Send the command again without it.")
	case errors.Is(err, aum.ErrDenied), errors.Is(err, aum.ErrNotEntitled):
		return assistant.Result{Kind: assistant.KindDenied, Message: "Your account cannot do that here."}
	case err != nil:
		log.Printf("⚠️ assistant: command claim (workspace %d): %v", actor.WorkspaceID, err)
		return fail(true, "That didn't go through. Try again.")
	}
	var kept routedCommand
	if ex.Status != aum.StatusSucceeded || json.Unmarshal(ex.Output, &kept) != nil || kept.Result.Kind == "" && kept.Tool == "" {
		return fail(true, "That didn't go through. Try again.")
	}
	if kept.Tool != "" {
		kept.Result.Call = &assistant.ToolCall{Name: kept.Tool, Input: json.RawMessage(kept.Input)}
	}
	return kept.Result
}

// saveThroughExecutor stores the proposed sale as a draft by running
// record_sale. The client's Idempotency-Key makes a retried command return
// the same draft; without one the server picks a fresh key, as each typed
// command is its own request.
func (h *AssistantHandler) saveThroughExecutor(r *http.Request, actor assistant.Actor, sale *assistant.SaleDraft, reply *assistantReply) {
	fail := func(retry bool, msg string) {
		reply.Result = assistant.Result{Kind: assistant.KindError, Retry: retry, Message: msg}
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			fail(true, "Could not keep that draft. Try again.")
			return
		}
		key = "cmd-" + hex.EncodeToString(b[:])
	}
	in := aum.RecordSaleInput{Payment: sale.Payment, Customer: sale.Customer}
	for _, l := range sale.Lines {
		in.Lines = append(in.Lines, aum.RecordSaleLine{ProductID: l.ProductID, Quantity: l.Quantity})
	}
	raw, _ := json.Marshal(in)
	ex, err := h.Exec.Execute(r.Context(), actor, aum.ToolRecordSale, key, raw)
	if err != nil {
		switch {
		case errors.Is(err, aum.ErrKeyReused), errors.Is(err, aum.ErrBadKey):
			// Retrying the same key can never work, and the message must
			// not say whose request holds it.
			fail(false, "That request code can't be used. Send the command again without it.")
		case errors.Is(err, aum.ErrDenied):
			fail(false, "Could not keep that draft.")
		default:
			log.Printf("⚠️ assistant: record_sale (workspace %d): %v", actor.WorkspaceID, err)
			fail(true, "Could not keep that draft. Try again.")
		}
		return
	}
	reply.Execution = &ex
	if ex.Status != aum.StatusSucceeded || !ex.Verified {
		fail(ex.Retryable, ex.Error)
		return
	}
	var out aum.SaleDraftOutput
	if err := json.Unmarshal(ex.Output, &out); err != nil {
		fail(true, "Could not keep that draft. Try again.")
		return
	}
	pv := out.Draft
	reply.Message = "Check this sale, fix anything, then confirm. Nothing is recorded until you do."
	if ex.Replayed && h.Drafts != nil {
		// A retried command shows the draft as it is now, so a sale that
		// was since recorded or cancelled never looks reviewable.
		fresh, err := h.Drafts.Preview(r.Context(), actor.WorkspaceID, pv.ID)
		if err != nil {
			log.Printf("⚠️ assistant: replayed draft %d (workspace %d): %v", pv.ID, actor.WorkspaceID, err)
			fail(true, "Could not load that draft. Try again.")
			return
		}
		pv = fresh
		switch pv.Status {
		case "posted":
			reply.Message = "Sale recorded."
		case "cancelled":
			reply.Message = "Draft cancelled. Nothing was recorded."
		}
	}
	reply.Draft = &pv
}

// runCommandTool runs the supplier_invoice or gross_profit tool the router
// proposed, once per Idempotency-Key, and answers with its stored result:
// the same Result the router would have given, plus the execution record.
func (h *AssistantHandler) runCommandTool(r *http.Request, actor assistant.Actor, call *assistant.ToolCall, reply *assistantReply) {
	fail := func(retry bool, msg string) {
		reply.Result = assistant.Result{Kind: assistant.KindError, Retry: retry, Message: msg}
	}
	key, err := idempotencyKey(r)
	if err != nil {
		fail(true, "That didn't go through. Try again.")
		return
	}
	ex, err := h.Exec.Execute(r.Context(), actor, call.Name, key, call.Input)
	if err != nil {
		switch {
		case errors.Is(err, aum.ErrKeyReused), errors.Is(err, aum.ErrBadKey):
			fail(false, "That request code can't be used. Send the command again without it.")
		case errors.Is(err, aum.ErrDenied):
			reply.Result = assistant.Result{Kind: assistant.KindDenied, Message: "Your account cannot do that here."}
		case errors.Is(err, aum.ErrBadInput):
			fail(true, "I could not make sense of that. Try saying it another way.")
		default:
			log.Printf("⚠️ assistant: %s (workspace %d): %v", call.Name, actor.WorkspaceID, err)
			fail(true, "That didn't go through. Try again.")
		}
		return
	}
	reply.Execution = &ex
	if ex.Status != aum.StatusSucceeded || !ex.Verified {
		fail(ex.Retryable, ex.Error)
		return
	}
	var out aum.CommandToolOutput
	if err := json.Unmarshal(ex.Output, &out); err != nil || out.Result == nil {
		fail(true, "That didn't go through. Try again.")
		return
	}
	reply.Result = *out.Result
}

// ServeDraft handles a sale draft's review (#569, #567):
//
//	GET  /assistant/drafts/{id}           the current preview
//	POST /assistant/drafts/{id}           edit {version, lines, payment, customer}
//	POST /assistant/drafts/{id}/cancel    {version}
//	POST /assistant/drafts/{id}/confirm   {version}
//
// The workspace comes from the session; a draft of another business is
// "not available". Anyone who may start a sale may finish one.
func (h *AssistantHandler) ServeDraft(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() || h.Drafts == nil ||
		!(acct.Role == domain.RoleOwner || acct.Role == domain.RoleAdmin || acct.Role == domain.RoleMember) {
		writeAssistant(w, http.StatusForbidden, assistant.Result{Kind: assistant.KindDenied, Message: "Your account cannot do that here."})
		return
	}
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		writeAssistant(w, http.StatusNotFound, assistant.Result{Kind: assistant.KindError, Message: "That draft is not available."})
		return
	}
	ws, ctx := acct.Workspace.ID, r.Context()
	if r.Method == http.MethodGet {
		pv, err := h.Drafts.Preview(ctx, ws, id)
		h.draftReply(w, ws, id, pv, err)
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeAssistant(w, http.StatusUnsupportedMediaType, assistant.Result{Kind: assistant.KindError, Message: "Send the change as JSON."})
		return
	}
	var body struct {
		Version  int                  `json:"version"`
		Lines    []assistant.SaleLine `json:"lines"`
		Payment  string               `json:"payment"`
		Customer string               `json:"customer"`
		Quote    string               `json:"quote"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || dec.More() || body.Version <= 0 {
		writeAssistant(w, http.StatusBadRequest, assistant.Result{Kind: assistant.KindError, Message: "That change was not readable. Try again."})
		return
	}
	var pv services.SalePreview
	switch r.PathValue("action") {
	case "":
		pv, err = h.Drafts.Edit(ctx, ws, id, body.Version, acct.User, assistant.SaleDraft{Lines: body.Lines, Payment: body.Payment, Customer: body.Customer})
	case "cancel":
		pv, err = h.Drafts.Cancel(ctx, ws, id, body.Version, acct.User)
	case "confirm":
		pv, err = h.Drafts.Confirm(ctx, ws, id, services.Approval{Version: body.Version, Quote: body.Quote, By: acct.User})
	default:
		http.NotFound(w, r)
		return
	}
	h.draftReply(w, ws, id, pv, err)
}

func (h *AssistantHandler) draftReply(w http.ResponseWriter, ws, id int, pv services.SalePreview, err error) {
	var de *services.DraftError
	switch {
	case err == nil:
		msg := "Check this sale, fix anything, then confirm."
		switch pv.Status {
		case "posted":
			msg = "Sale recorded."
		case "cancelled":
			msg = "Draft cancelled. Nothing was recorded."
		}
		writeJSON(w, http.StatusOK, assistantReply{Result: assistant.Result{Kind: assistant.KindSaleDraft, Message: msg}, Draft: &pv})
	case errors.As(err, &de):
		reply := assistantReply{Result: assistant.Result{Kind: assistant.KindError, Message: de.Message}}
		status := http.StatusUnprocessableEntity
		if de.Stale {
			status = http.StatusConflict
		}
		// Show what is true now, so the owner can fix it and confirm.
		if fresh, ferr := h.Drafts.Preview(context.Background(), ws, id); ferr == nil {
			reply.Draft = &fresh
		}
		writeJSON(w, status, reply)
	default:
		log.Printf("⚠️ assistant draft %d (workspace %d): %v", id, ws, err)
		writeJSON(w, http.StatusServiceUnavailable, assistantReply{Result: assistant.Result{Kind: assistant.KindError, Retry: true,
			Message: "That didn't go through. Nothing was recorded twice; try again."}})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAssistant(w http.ResponseWriter, status int, res assistant.Result) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(res)
}
