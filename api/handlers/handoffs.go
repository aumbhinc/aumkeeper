package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// HandoffsHandler passes unfinished checklist steps to the next shift:
//
//	POST /checklists/handoff           hand off an unticked step with a note (anyone)
//	POST /handoffs/{id}/resolve        mark a handoff resolved (anyone)
type HandoffsHandler struct {
	Service *services.ChecklistService // nil without a database
}

func NewHandoffsHandler(svc *services.ChecklistService) *HandoffsHandler {
	return &HandoffsHandler{Service: svc}
}

func (h *HandoffsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/checklists/handoff" && r.Method == http.MethodPost:
		h.hand(w, r)
	case r.Method == http.MethodPost && r.PathValue("id") != "" && r.URL.Path == "/handoffs/"+r.PathValue("id")+"/resolve":
		h.resolve(w, r)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *HandoffsHandler) hand(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.PostFormValue("next"), "/myday")
	if h.Service == nil {
		http.Error(w, "Unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	acct, _ := AccountFrom(r.Context())
	item, _ := strconv.Atoi(r.PostFormValue("item"))
	created, err := h.Service.Hand(r.Context(), acct, item, r.PostFormValue("note"))
	switch {
	case errors.Is(err, services.ErrChecklistMissing):
		http.Redirect(w, r, withQuery(next, "err=checklist"), http.StatusSeeOther)
	case errors.Is(err, services.ErrHandoffDone):
		http.Redirect(w, r, withQuery(next, "err=handoff_done"), http.StatusSeeOther)
	case errors.Is(err, services.ErrHandoffNote):
		http.Redirect(w, r, withQuery(next, "err=handoff_note"), http.StatusSeeOther)
	case err != nil:
		log.Println("❌ hand off checklist step:", err)
		http.Redirect(w, r, withQuery(next, "err=failed"), http.StatusSeeOther)
	case !created:
		http.Redirect(w, r, withQuery(next, "msg=handoff_dup")+"#handoffs", http.StatusSeeOther)
	default:
		http.Redirect(w, r, withQuery(next, "msg=handed_off")+"#handoffs", http.StatusSeeOther)
	}
}

func (h *HandoffsHandler) resolve(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		http.Error(w, "Unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	acct, _ := AccountFrom(r.Context())
	id, _ := strconv.Atoi(r.PathValue("id"))
	err := h.Service.ResolveHandoff(r.Context(), acct, id)
	switch {
	case errors.Is(err, services.ErrHandoffMissing):
		http.Redirect(w, r, "/myday?err=handoff_missing#handoffs", http.StatusSeeOther)
	case err != nil:
		log.Println("❌ resolve handoff:", err)
		http.Redirect(w, r, "/myday?err=failed#handoffs", http.StatusSeeOther)
	default:
		http.Redirect(w, r, "/myday?msg=handoff_resolved#handoffs", http.StatusSeeOther)
	}
}

// HandoffCards turns open handoffs into the cards My Day shows.
func HandoffCards(hs []domain.Handoff, loc *time.Location) []render.HandoffCard {
	if loc == nil {
		loc = time.UTC
	}
	cards := make([]render.HandoffCard, 0, len(hs))
	for _, h := range hs {
		cards = append(cards, render.HandoffCard{
			ID: h.ID, Checklist: h.ChecklistName, Item: h.ItemTitle, Note: h.Note,
			By: h.ByName, When: h.CreatedAt.In(loc).Format("Jan 2, 3:04 PM"),
		})
	}
	return cards
}
