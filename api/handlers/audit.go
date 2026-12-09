package handlers

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

type AuditReader interface {
	List(context.Context, int, int, int64) ([]domain.AuditEvent, error)
}

type AuditHandler struct {
	renderer *render.Renderer
	store    AuditReader
	fallback *time.Location
}

func NewAuditHandler(r *render.Renderer, store AuditReader, fallback *time.Location) *AuditHandler {
	return &AuditHandler{renderer: r, store: store, fallback: fallback}
}

func (h *AuditHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	w.Header().Set("Cache-Control", "private, no-store")
	if !ok || acct.Workspace == nil || acct.Role != domain.RoleOwner {
		http.Error(w, "Only the business owner can view audit history.", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	if h.store == nil {
		http.Error(w, "Audit history is unavailable.", http.StatusServiceUnavailable)
		return
	}
	var before int64
	if value := r.URL.Query().Get("before"); value != "" {
		var err error
		before, err = strconv.ParseInt(value, 10, 64)
		if err != nil || before <= 0 {
			http.Error(w, "Invalid audit history page.", http.StatusBadRequest)
			return
		}
	}
	events, err := h.store.List(r.Context(), acct.Workspace.ID, acct.User.ID, before)
	if err != nil {
		log.Printf("read audit history: %v", err)
		http.Error(w, "Audit history could not be loaded.", http.StatusInternalServerError)
		return
	}
	view := render.AuditView{Older: before > 0}
	if len(events) > repository.AuditPageSize {
		events = events[:repository.AuditPageSize]
		view.Next = "/data/audit?before=" + strconv.FormatInt(events[len(events)-1].ID, 10)
	}
	loc := config.BusinessLocation(r.Context(), h.fallback)
	for _, event := range events {
		action := map[string]string{"insert": "Added", "update": "Changed", "delete": "Removed"}[event.Action]
		view.Rows = append(view.Rows, render.AuditRow{
			At: event.RecordedAt.In(loc).Format("Jan 2, 2006, 3:04 PM MST"), Actor: event.Actor,
			Subject: event.Subject, ID: event.SubjectID, Action: action, Fields: strings.Join(event.Fields, ", "),
		})
	}
	h.renderer.OK(w, "audit", &render.RenderData{
		Account: accountBar(acct), Title: "Audit history", Description: "Important changes in your workspace",
		Page: "data", Audit: view,
	})
}
