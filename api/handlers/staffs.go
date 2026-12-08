package handlers

import (
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

type StaffsHandler struct {
	Renderer     *render.Renderer
	StaffService *services.StaffService // nil when no database is configured
	Tasks        *services.TaskService  // nil: no task feed
	Location     *time.Location
}

func NewStaffsHandler(r *render.Renderer, svc *services.StaffService) *StaffsHandler {
	return &StaffsHandler{Renderer: r, StaffService: svc, Location: time.UTC}
}

// WithTasks shows each staff member's tasks, with dates in loc.
func (h *StaffsHandler) WithTasks(tasks *services.TaskService, loc *time.Location) *StaffsHandler {
	h.Tasks = tasks
	if loc != nil {
		h.Location = loc
	}
	return h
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
		byStaff := h.tasksByStaff(r, data)
		selected, _ := strconv.Atoi(r.URL.Query().Get("staff"))
		found := false
		for _, s := range staff {
			name := strings.Join(strings.Fields(s.FirstName+" "+s.MiddleName+" "+s.LastName), " ")
			row := render.StaffRow{
				ID: s.ID, Name: name, Role: s.Role, Status: s.Status,
				Tasks: byStaff[s.ID], Selected: s.ID == selected,
			}
			for _, t := range row.Tasks {
				if t.Status != domain.TaskDone {
					row.OpenTasks++
				}
			}
			found = found || row.Selected
			data.Staff = append(data.Staff, row)
		}
		if !found && len(data.Staff) > 0 {
			data.Staff[0].Selected = true
		}
	}

	q := r.URL.Query()
	data.StaffNotice = map[string]string{
		"added":   "Staff member added.",
		"updated": "Changes saved.",
		"deleted": "Staff member deleted.",
	}[q.Get("msg")]
	if n, ok := TaskNotices[q.Get("msg")]; ok {
		data.StaffNotice = n
	}
	if e, ok := TaskErrors[q.Get("err")]; ok {
		data.StaffNotice = e
	}

	h.Renderer.OK(w, "staffs", data)
}

// tasksByStaff loads the workspace's current tasks grouped by staff ID.
func (h *StaffsHandler) tasksByStaff(r *http.Request, data *render.RenderData) map[int][]render.TaskRow {
	if acct, ok := AccountFrom(r.Context()); ok {
		data.Tasks.CanDelete = acct.CanManageTeam()
	}
	if h.Tasks == nil {
		data.Tasks.Unavailable = true
		return nil
	}
	tasks, err := h.Tasks.RecentTasks(r.Context(), workspaceID(r))
	if err != nil {
		log.Println("❌ RecentTasks error:", err)
		data.Tasks.Unavailable = true
		return nil
	}
	out := map[int][]render.TaskRow{}
	for _, row := range TaskRows(tasks, time.Now(), h.Location) {
		if row.StaffID > 0 {
			out[row.StaffID] = append(out[row.StaffID], row)
		}
	}
	return out
}
