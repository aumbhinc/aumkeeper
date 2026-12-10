package handlers

import (
	"net/http"
	"time"

	"aumkeeper/api/viewdata"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

type HomeHandler struct {
	Renderer *render.Renderer
	// Sessions, if set, sends people who are already signed in straight
	// to the app instead of asking them for a sign-in email again.
	Sessions *services.OnboardingService
}

// WithSessions sends signed-in visitors of / to their dashboard.
func (h *HomeHandler) WithSessions(svc *services.OnboardingService) *HomeHandler {
	h.Sessions = svc
	return h
}

func NewHomeHandler(renderer *render.Renderer) *HomeHandler {
	return &HomeHandler{Renderer: renderer}
}

func (h *HomeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {

	// Mounted at "/", this also receives every path no other route claims.
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	if r.Method != http.MethodGet {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	q := r.URL.Query()
	if h.Sessions != nil && q.Get("err") == "" && q.Get("msg") == "" {
		if c, err := r.Cookie(SessionCookie); err == nil {
			if acct, err := h.Sessions.Account(r.Context(), c.Value); err == nil {
				http.Redirect(w, r, nextStep(acct), http.StatusSeeOther)
				return
			}
		}
	}

	layout := viewdata.Layout{
		Title:       "Home",
		Description: "AumKeeper ERP platform",
		Year:        time.Now().Year(),
		Page:        "home",
	}

	h.Renderer.OK(w, "home", &render.RenderData{
		Title:       layout.Title,
		Description: layout.Description,
		Page:        "home",
		Auth: render.AuthView{
			Error:  homeErrors[q.Get("err")],
			Notice: homeNotices[q.Get("msg")],
		},
	})
}
