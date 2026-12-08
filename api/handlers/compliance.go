package handlers

import (
	"log"
	"net/http"

	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// ComplianceHandler serves the compliance checklist (/compliance).
type ComplianceHandler struct {
	Renderer   *render.Renderer
	Compliance *services.ComplianceService // nil when no database is configured
}

func NewComplianceHandler(r *render.Renderer, svc *services.ComplianceService) *ComplianceHandler {
	return &ComplianceHandler{Renderer: r, Compliance: svc}
}

func (h *ComplianceHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	data := &render.RenderData{Title: "Compliance", Description: "Records that need attention", Page: "compliance"}
	v := &data.Compliance

	if h.Compliance == nil {
		v.Unavailable = true
	} else if checks, err := h.Compliance.Checks(r.Context(), workspaceID(r)); err != nil {
		log.Println("❌ Compliance error:", err)
		v.Unavailable = true
	} else {
		for _, c := range checks {
			v.Checks = append(v.Checks, render.ComplianceRow{
				Area: c.Area, Severity: c.Severity, Title: c.Title, Fix: c.Fix, Link: c.Link,
				Count: c.Count, Examples: c.Examples, More: c.Count - len(c.Examples),
			})
			if c.Count > 0 {
				v.Open++
			} else {
				v.Passed++
			}
		}
	}
	h.Renderer.OK(w, "compliance", data)
}
