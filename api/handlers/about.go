package handlers

import (
	"net/http"

	"aumkeeper/internal/render"
)

// AboutHandler serves the public company introduction (GET /about): the
// mission, what AumKeeper is today and what it stands for (issues 731,
// 1148).
// It makes no plan or price claims; those live with the shared plan
// definitions.
type AboutHandler struct{ Renderer *render.Renderer }

func NewAboutHandler(r *render.Renderer) *AboutHandler { return &AboutHandler{Renderer: r} }

func (h *AboutHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.Renderer.OK(w, "about", &render.RenderData{
		Title:       "About AumKeeper — Helping American Businesses Prosper",
		Description: "AumKeeper helps American businesses prosper: simpler operations, lower unnecessary costs and more time for owners, with technology built on compassion.",
		Page:        "about",
	})
}
