package handlers

import (
	"net/http"

	"aumkeeper/internal/render"
)

// HelpHandler serves the public help page (GET /help): the questions new
// businesses ask most and how to reach support. It needs no sign-in, so
// people stuck at sign-in can use it too.
type HelpHandler struct {
	Renderer               *render.Renderer
	FounderDirectAvailable bool
}

func NewHelpHandler(r *render.Renderer) *HelpHandler { return &HelpHandler{Renderer: r} }

func (h *HelpHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.Renderer.OK(w, "help", &render.RenderData{
		Title:                  "Help",
		Description:            "Answers to common questions and how to reach AumKeeper support",
		Page:                   "help",
		Help:                   render.Help(),
		FounderDirectAvailable: h.FounderDirectAvailable,
	})
}
