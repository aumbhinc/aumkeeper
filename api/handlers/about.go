package handlers

import (
	"net/http"

	"aumkeeper/internal/render"
)

// AboutHandler serves the public company introduction (GET /about): the
// mission, what AumKeeper does today and what it stands for (issue 731).
// It makes no plan or price claims; those live with the shared plan
// definitions.
type AboutHandler struct{ Renderer *render.Renderer }

func NewAboutHandler(r *render.Renderer) *AboutHandler { return &AboutHandler{Renderer: r} }

func (h *AboutHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.Renderer.OK(w, "about", &render.RenderData{
		Title:       "About AumKeeper",
		Description: "AumKeeper helps independent American businesses improve their bottom line and stay in control: sales, stock, money, staff and customers in one place.",
		Page:        "about",
	})
}
