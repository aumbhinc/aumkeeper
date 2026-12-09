package handlers

import (
	"context"
	"log"
	"net/http"

	"aumkeeper/internal/digest"
	"aumkeeper/internal/render"
)

// DigestPrefs reads and saves what each person wants in their daily
// digest (repository.DigestStore).
type DigestPrefs interface {
	Prefs(ctx context.Context, workspaceID, userID int) (digest.Prefs, error)
	SetPrefs(ctx context.Context, workspaceID, userID int, p digest.Prefs) error
}

// NotificationsHandler serves the daily digest settings (#63):
// GET /notifications shows them, POST saves them for the signed-in owner
// or admin.
type NotificationsHandler struct {
	Renderer *render.Renderer
	Prefs    DigestPrefs // nil without a database
	MailOn   bool
}

func NewNotificationsHandler(r *render.Renderer, prefs DigestPrefs, mailOn bool) *NotificationsHandler {
	return &NotificationsHandler{Renderer: r, Prefs: prefs, MailOn: mailOn}
}

func (h *NotificationsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	data := &render.RenderData{Title: "Daily email", Description: "Choose what your daily email includes", Page: "notifications",
		Account: accountBar(acct)}
	v := &data.Notifications
	v.CanManage, v.MailOn = acct.CanManageTeam(), h.MailOn

	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost:
		if !v.CanManage {
			http.Error(w, "Only owners and admins get the daily email.", http.StatusForbidden)
			return
		}
		if h.Prefs == nil {
			http.Error(w, "Settings are unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
			return
		}
		p := digest.Prefs{
			Tasks:    r.PostFormValue("tasks") == "1",
			Stock:    r.PostFormValue("stock") == "1",
			Invoices: r.PostFormValue("invoices") == "1",
		}
		if err := h.Prefs.SetPrefs(r.Context(), acct.Workspace.ID, acct.User.ID, p); err != nil {
			log.Println("❌ save digest prefs:", err)
			http.Error(w, "Your choices could not be saved. Please try again.", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/notifications?saved=1", http.StatusSeeOther)
		return
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	if v.CanManage {
		if h.Prefs == nil {
			v.Unavailable = true
		} else if p, err := h.Prefs.Prefs(r.Context(), acct.Workspace.ID, acct.User.ID); err != nil {
			log.Println("❌ load digest prefs:", err)
			v.Unavailable = true
		} else {
			v.Tasks, v.Stock, v.Invoices = p.Tasks, p.Stock, p.Invoices
			if r.URL.Query().Get("saved") == "1" {
				if p.Off() {
					v.Notice = "Saved. You won't get the daily email."
				} else {
					v.Notice = "Saved."
				}
			}
		}
	}
	h.Renderer.OK(w, "notifications", data)
}
