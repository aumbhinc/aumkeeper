package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"strconv"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/services"
)

// ParkedSalesHandler parks and resumes counter sales from the order page
// (#443):
//
//	GET  /addorder/parked                 open parked sales
//	POST /addorder/parked                 park {label, cart}
//	POST /addorder/parked/{id}/open       take it back to the till
//	POST /addorder/parked/{id}/resume     the same, from older pages
//	POST /addorder/parked/{id}/discard    throw it away
//
// The workspace comes from the session; a parked sale of another business
// is "not available". Anyone who may ring up a sale may park or resume one.
type ParkedSalesHandler struct {
	Sales *services.ParkedSales
}

type parkedReply struct {
	Message string                   `json:"message,omitempty"`
	Parked  []services.ParkedSummary `json:"parked,omitempty"`
	Sale    *services.ParkedSummary  `json:"sale,omitempty"`
	Resumed *services.ResumedSale    `json:"resumed,omitempty"`
	Gone    bool                     `json:"gone,omitempty"`
	// Used: the sale was not parked, because its one-time key was already
	// used up. The till keeps it until the cashier says what it is.
	Used bool `json:"used,omitempty"`
	// Today is the business's calendar day, sent with a resumed sale: the
	// till's page may have been open since an earlier day.
	Today string `json:"today,omitempty"`
}

func (h *ParkedSalesHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() || h.Sales == nil ||
		!(acct.Role == domain.RoleOwner || acct.Role == domain.RoleAdmin || acct.Role == domain.RoleMember) {
		writeJSON(w, http.StatusForbidden, parkedReply{Message: "Your account cannot do that here."})
		return
	}
	ws, ctx := acct.Workspace.ID, r.Context()
	action, idText := r.PathValue("action"), r.PathValue("id")

	if r.Method == http.MethodGet && idText == "" {
		list, err := h.Sales.List(ctx, ws)
		if err != nil {
			h.fail(w, ws, err)
			return
		}
		writeJSON(w, http.StatusOK, parkedReply{Parked: list})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, parkedReply{Message: "Send the sale as JSON."})
		return
	}

	if idText == "" {
		var body struct {
			Label string              `json:"label"`
			Cart  services.ParkedCart `json:"cart"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil || dec.More() {
			writeJSON(w, http.StatusBadRequest, parkedReply{Message: "That sale was not readable. Try again."})
			return
		}
		// The currency is the business's, whatever the page sent.
		body.Cart.Currency = businessCurrency(r).Code
		sum, err := h.Sales.Park(ctx, ws, acct.User, body.Label, body.Cart)
		if err != nil {
			h.fail(w, ws, err)
			return
		}
		writeJSON(w, http.StatusOK, parkedReply{Message: "Sale parked. Nothing was charged and stock didn't change.", Sale: &sum})
		return
	}

	id, err := strconv.Atoi(idText)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusNotFound, parkedReply{Message: "That parked sale is not available.", Gone: true})
		return
	}
	switch action {
	case "resume", "open":
		// open is resume from a page that sends a token. A server too old to
		// keep it doesn't know open, so the sale stays parked.
		// token names the till's request, so it can be sent again when the
		// answer was lost.
		var body struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, parkedReply{Message: "That request was not readable. Try again."})
			return
		}
		res, err := h.Sales.Resume(ctx, ws, id, acct.User, body.Token)
		if err != nil {
			h.fail(w, ws, err)
			return
		}
		msg := "Sale picked up. Check it, then take payment."
		if len(res.Changes) > 0 {
			msg = "Sale picked up. Some things changed since it was parked; check them before taking payment."
		}
		today := time.Now().In(config.BusinessLocation(ctx, config.Location())).Format(time.DateOnly)
		writeJSON(w, http.StatusOK, parkedReply{Message: msg, Resumed: &res, Today: today})
	case "discard":
		if err := h.Sales.Discard(ctx, ws, id, acct.User); err != nil {
			h.fail(w, ws, err)
			return
		}
		writeJSON(w, http.StatusOK, parkedReply{Message: "Parked sale discarded. Nothing was recorded."})
	default:
		http.NotFound(w, r)
	}
}

func (h *ParkedSalesHandler) fail(w http.ResponseWriter, ws int, err error) {
	var pe *services.ParkError
	if errors.As(err, &pe) {
		status := http.StatusUnprocessableEntity
		if pe.Gone || pe.Used {
			status = http.StatusConflict
		}
		writeJSON(w, status, parkedReply{Message: pe.Message, Gone: pe.Gone, Used: pe.Used})
		return
	}
	log.Printf("⚠️ parked sales (workspace %d): %v", ws, err)
	writeJSON(w, http.StatusServiceUnavailable, parkedReply{Message: "That didn't go through. Try again in a moment."})
}
