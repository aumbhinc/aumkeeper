package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// FeedbackHandler takes feedback from any signed-in user (even when the
// workspace is read-only) and gives AumKeeper's own team an inbox.
//
//	POST /feedback               kind, message, page → 200 JSON, or a redirect back
//	GET  /admin/feedback         the inbox (?status=new|planned|done|declined)
//	POST /admin/feedback/{id}    status, issue_url, note
//
// Mount /admin behind RequireWorkspaceOrPlatformAdmin, the rest behind RequireWorkspace.
type FeedbackHandler struct {
	Renderer *render.Renderer
	Service  *services.FeedbackService // nil without a database
	Limit    *RateLimiter
}

func NewFeedbackHandler(r *render.Renderer, svc *services.FeedbackService) *FeedbackHandler {
	return &FeedbackHandler{Renderer: r, Service: svc, Limit: NewRateLimiter(20, time.Hour)}
}

func (h *FeedbackHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	switch {
	case r.URL.Path == "/feedback" && r.Method == http.MethodPost:
		h.submit(w, r)
	case !ok || h.Service == nil || !h.Service.IsAdmin(acct.User.Email):
		http.NotFound(w, r)
	case r.URL.Path == "/admin/feedback" && r.Method == http.MethodGet:
		h.inbox(w, r)
	case strings.HasPrefix(r.URL.Path, "/admin/feedback/") && r.Method == http.MethodPost:
		h.update(w, r)
	default:
		http.NotFound(w, r)
	}
}

func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

func (h *FeedbackHandler) submit(w http.ResponseWriter, r *http.Request) {
	reply := func(status int, msg string) {
		if wantsJSON(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(map[string]any{"ok": status == http.StatusOK, "message": msg})
			return
		}
		back := safeNext(r.PostFormValue("page"), "/dashboard")
		if status != http.StatusOK {
			http.Error(w, msg, status)
			return
		}
		http.Redirect(w, r, back, http.StatusSeeOther)
	}
	acct, ok := AccountFrom(r.Context())
	if !ok || h.Service == nil {
		reply(http.StatusServiceUnavailable, "Feedback can't be sent right now. Please email us instead.")
		return
	}
	if !h.Limit.Allow(fmt.Sprintf("u%d", acct.User.ID)) {
		reply(http.StatusTooManyRequests, "Thanks! You've sent a lot of feedback this hour. Please try again later.")
		return
	}
	_, err := h.Service.Submit(r.Context(), acct, r.PostFormValue("kind"), r.PostFormValue("message"),
		r.PostFormValue("page"), r.UserAgent())
	switch {
	case errors.Is(err, services.ErrFeedbackInvalid):
		reply(http.StatusUnprocessableEntity, err.Error())
	case err != nil:
		log.Println("❌ feedback error:", err)
		reply(http.StatusInternalServerError, "Feedback can't be sent right now. Please try again.")
	default:
		reply(http.StatusOK, "Thank you! We read every message.")
	}
}

func (h *FeedbackHandler) inbox(w http.ResponseWriter, r *http.Request) {
	acct, _ := AccountFrom(r.Context())
	status := r.URL.Query().Get("status")
	view := render.FeedbackAdminView{Status: status}
	if r.URL.Query().Get("saved") == "1" {
		view.Notice = "Saved."
	}
	if e := r.URL.Query().Get("err"); e != "" {
		view.Error = map[string]string{"link": "The issue link must start with https://", "missing": "That feedback no longer exists."}[e]
	}
	items, counts, err := h.Service.List(r.Context(), status)
	if err != nil {
		log.Println("❌ feedback inbox error:", err)
		view.Error = "Feedback can't be loaded right now."
	}
	total := 0
	for _, n := range counts {
		total += n
	}
	view.Filters = append(view.Filters, render.FeedbackFilter{Key: "", Label: "All", Count: total, Active: status == ""})
	for _, s := range services.FeedbackStatuses {
		view.Filters = append(view.Filters, render.FeedbackFilter{Key: s, Label: strings.ToUpper(s[:1]) + s[1:], Count: counts[s], Active: status == s})
	}
	for _, f := range items {
		view.Items = append(view.Items, render.FeedbackRow{
			ID: f.ID, Kind: f.Kind, Message: f.Message, Page: f.Page, From: f.UserEmail,
			Business: f.WorkspaceName, When: f.CreatedAt.Format("Jan 2, 3:04 PM"), Status: f.Status,
			IssueURL: f.IssueURL, Note: f.TeamNote,
		})
	}
	view.Statuses = services.FeedbackStatuses
	data := &render.RenderData{Title: "Feedback", Page: "feedback_admin", Account: accountBar(acct), FeedbackAdmin: view}
	data.Auth.UserEmail = acct.User.Email
	h.Renderer.OK(w, "feedback_admin", data)
}

func (h *FeedbackHandler) update(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/admin/feedback/"))
	back := "/admin/feedback"
	if s := r.PostFormValue("filter"); s != "" {
		back += "?status=" + s + "&"
	} else {
		back += "?"
	}
	err := h.Service.Update(r.Context(), id, r.PostFormValue("status"), r.PostFormValue("issue_url"), r.PostFormValue("note"))
	switch {
	case errors.Is(err, services.ErrFeedbackNotFound):
		http.Redirect(w, r, back+"err=missing", http.StatusSeeOther)
	case errors.Is(err, services.ErrFeedbackInvalid):
		http.Error(w, "Unknown status.", http.StatusUnprocessableEntity)
	case err != nil && strings.Contains(err.Error(), "https://"):
		http.Redirect(w, r, back+"err=link", http.StatusSeeOther)
	case err != nil:
		log.Println("❌ feedback update error:", err)
		http.Error(w, "Something went wrong. Please try again.", http.StatusInternalServerError)
	default:
		http.Redirect(w, r, back+fmt.Sprintf("saved=1#f%d", id), http.StatusSeeOther)
	}
}
