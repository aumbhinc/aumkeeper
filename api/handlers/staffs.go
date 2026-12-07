package handlers

import (
	"log"
	"net/http"
	"strings"

	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

type StaffsHandler struct {
	Renderer     *render.Renderer
	StaffService *services.StaffService // nil when no database is configured
}

func NewStaffsHandler(r *render.Renderer, svc *services.StaffService) *StaffsHandler {
	return &StaffsHandler{Renderer: r, StaffService: svc}
}

func (h *StaffsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	data := &render.RenderData{
		Title:       "Staff Manager",
		Description: "Manage staff, roles, payroll",
		Page:        "staffs",
	}

	if h.StaffService == nil {
		data.StaffUnavailable = true
	} else if staff, err := h.StaffService.ListStaff(r.Context(), workspaceID(r)); err != nil {
		log.Println("❌ ListStaff error:", err)
		data.StaffUnavailable = true
	} else {
		for _, s := range staff {
			name := strings.Join(strings.Fields(s.FirstName+" "+s.MiddleName+" "+s.LastName), " ")
			data.Staff = append(data.Staff, render.StaffRow{
				ID: s.ID, Name: name, Role: s.Role, Status: s.Status,
			})
		}
	}

	data.StaffNotice = map[string]string{
		"added":   "Staff member added.",
		"updated": "Changes saved.",
		"deleted": "Staff member deleted.",
	}[r.URL.Query().Get("msg")]

	h.Renderer.OK(w, "staffs", data)
}
