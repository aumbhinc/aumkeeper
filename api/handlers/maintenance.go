package handlers

import (
	"errors"
	"net/http"
	"strconv"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

const maintenanceURL = "/tasks?view=maintenance"

// Render one workspace repair without internal comments or review notes.
func (h *TasksHandler) maintenanceOrder(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.URL.Query().Get("order"))
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	if h.Tasks == nil {
		http.Error(w, "Maintenance orders are unavailable.", http.StatusServiceUnavailable)
		return
	}
	t, err := h.Tasks.GetTask(r.Context(), workspaceID(r), id)
	if errors.Is(err, services.ErrTaskNotFound) || (err == nil && t.Kind != domain.TaskKindMaintenance) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Could not load the maintenance order.", http.StatusServiceUnavailable)
		return
	}
	rows := TaskRows([]domain.Task{t}, h.Now(), config.BusinessLocation(r.Context(), h.Location))
	AttachTaskMedia(r, h.Tasks, rows)
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.OK(w, "maintenance_order", &render.RenderData{
		Title: "Maintenance Order MO-" + strconv.Itoa(id), Page: "tasks", Account: accountFor(r), Tasks: render.TasksView{Rows: rows},
	})
}
