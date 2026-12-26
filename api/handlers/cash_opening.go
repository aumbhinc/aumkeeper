package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// CashOpeningPath is the owner's review page for the one-time opening cash
// adjustment (#831).
const CashOpeningPath = "/cash-opening"

// CashOpeningStore is the part of repository.CashDrawerStore this page uses.
type CashOpeningStore interface {
	CashOpening(ctx context.Context, ws int) (repository.CashOpening, error)
	AdjustCashOpening(ctx context.Context, ws, actor int, confirmCents int64) (repository.CashOpening, error)
}

// CashOpeningHandler shows the cash history before the first synced drawer
// day and lets the owner confirm clearing it to Opening balance equity, once.
// Owners, administrators and accountants may review it; only the owner confirms, and the
// store checks that again inside the posting transaction.
type CashOpeningHandler struct {
	renderer *render.Renderer
	store    CashOpeningStore
}

func NewCashOpeningHandler(r *render.Renderer, store CashOpeningStore) *CashOpeningHandler {
	return &CashOpeningHandler{renderer: r, store: store}
}

func (h *CashOpeningHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || !mayUseBooks(r, acct) {
		http.Error(w, "Only an owner or administrator can review the opening cash adjustment.", http.StatusForbidden)
		return
	}
	if h.store == nil {
		http.Error(w, "The opening cash adjustment is unavailable.", http.StatusServiceUnavailable)
		return
	}
	ws := acct.Workspace.ID
	var message string
	status := http.StatusOK
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost:
		if acct.Role != domain.RoleOwner {
			http.Error(w, "Only the owner can confirm the opening cash adjustment.", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 2048)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid opening cash form.", http.StatusBadRequest)
			return
		}
		reviewed, err := strconv.ParseInt(r.PostForm.Get("reviewed_cents"), 10, 64)
		if err != nil {
			http.Error(w, "Review the amount again before confirming.", http.StatusBadRequest)
			return
		}
		state, err := h.store.CashOpening(r.Context(), ws)
		switch {
		case err == nil && state.Adjusted:
			message, status = "The opening adjustment was already confirmed. Nothing was posted.", http.StatusConflict
		case err == nil && state.HistoryCents == 0:
			message, status = "There is no cash history to adjust. Nothing was posted.", http.StatusUnprocessableEntity
		case err == nil:
			_, err = h.store.AdjustCashOpening(r.Context(), ws, acct.User.ID, reviewed)
			switch {
			case err == nil:
				http.Redirect(w, r, CashOpeningPath, http.StatusSeeOther)
				return
			case errors.Is(err, repository.ErrDrawerRole):
				http.Error(w, "Only the owner can confirm the opening cash adjustment.", http.StatusForbidden)
				return
			case errors.Is(err, repository.ErrOpeningChanged):
				message, status = err.Error()+" Nothing was posted.", http.StatusConflict
			case errors.Is(err, repository.ErrOpeningNoAnchor):
				message, status = err.Error(), http.StatusUnprocessableEntity
			case errors.Is(err, accounting.ErrPeriodClosed):
				message, status = err.Error()+" Nothing was posted.", http.StatusUnprocessableEntity
			default:
				log.Printf("adjust cash opening: %v", err)
				http.Error(w, "The opening adjustment could not be saved.", http.StatusInternalServerError)
				return
			}
		case errors.Is(err, repository.ErrOpeningNoAnchor):
			message, status = err.Error(), http.StatusUnprocessableEntity
		default:
			log.Printf("read cash opening: %v", err)
			http.Error(w, "The opening adjustment could not be loaded.", http.StatusInternalServerError)
			return
		}
	default:
		w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	view := render.CashOpeningView{State: "no-anchor", CanConfirm: acct.Role == domain.RoleOwner, Error: message}
	state, err := h.store.CashOpening(r.Context(), ws)
	switch {
	case err == nil:
		view.AnchorDate, view.AnchorDay = state.Anchor.Format("2006-01-02"), state.Anchor.Format("Monday, Jan 2, 2006")
		view.Cents = state.HistoryCents
		view.More = state.HistoryCents > 0
		amount := state.HistoryCents
		if amount < 0 {
			amount = -amount
		}
		view.Amount = businessCurrency(r).Format(domain.Dollars(amount))
		switch {
		case state.Adjusted:
			view.State = "done"
		case state.HistoryCents == 0:
			view.State = "none"
		default:
			view.State = "proposed"
		}
	case errors.Is(err, repository.ErrOpeningNoAnchor):
	default:
		log.Printf("read cash opening: %v", err)
		http.Error(w, "The opening adjustment could not be loaded.", http.StatusInternalServerError)
		return
	}
	h.renderer.RenderStatus(w, status, "cash_opening", &render.RenderData{
		Account: accountBar(acct), Title: "Opening cash adjustment", Description: "Clear cash history from before the drawer",
		Page: "cash-opening", CashOpening: view,
	})
}
