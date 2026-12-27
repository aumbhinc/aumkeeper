package handlers

import (
	"context"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

type StaffsHandler struct {
	Renderer     *render.Renderer
	StaffService *services.StaffService                                  // nil when no database is configured
	Tasks        *services.TaskService                                   // nil: no task feed
	Clock        *services.TimeClockService                              // nil: no clock status
	Applicants   func(ctx context.Context, workspaceID int) (int, error) // nil: no count of new applicants
	Location     *time.Location
	now          func() time.Time
}

func NewStaffsHandler(r *render.Renderer, svc *services.StaffService) *StaffsHandler {
	return &StaffsHandler{Renderer: r, StaffService: svc, Location: time.UTC, now: time.Now}
}

// WithClock shows who is clocked in and lets the page clock people in
// and out.
func (h *StaffsHandler) WithClock(clock *services.TimeClockService) *StaffsHandler {
	h.Clock = clock
	return h
}

// WithApplicants shows managers how many new job applications there are (#467).
func (h *StaffsHandler) WithApplicants(count func(ctx context.Context, workspaceID int) (int, error)) *StaffsHandler {
	h.Applicants = count
	return h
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

	if acct, ok := AccountFrom(r.Context()); ok {
		data.StaffCanManage = acct.CanManageTeam()
	}
	// Members see who is on the clock but clock only themselves, from My
	// day (issue 701).
	data.StaffSummary.CanClock = canManage(r)

	if h.Applicants != nil && data.StaffCanManage {
		n, err := h.Applicants(r.Context(), workspaceID(r))
		if err != nil {
			log.Println("❌ new applicants:", err)
		}
		data.StaffSummary.NewApplicants = n
	}

	if h.StaffService == nil {
		data.StaffUnavailable = true
	} else if staff, err := h.StaffService.ListStaff(r.Context(), workspaceID(r)); err != nil {
		log.Println("❌ ListStaff error:", err)
		data.StaffUnavailable = true
	} else {
		byStaff := h.tasksByStaff(r, data)
		open := h.openShifts(r)
		now := h.now()
		selected, _ := strconv.Atoi(r.URL.Query().Get("staff"))
		for _, s := range staff {
			name := strings.Join(strings.Fields(s.FirstName+" "+s.MiddleName+" "+s.LastName), " ")
			row := render.StaffRow{
				ID: s.ID, Name: name, Initials: initials(name), Role: s.Role, Status: s.Status,
				Code: s.EmployeeCode, Email: s.Email, Phone: s.PhoneNumber,
				Tasks: byStaff[s.ID], Selected: s.ID == selected,
			}
			if row.Status == "" {
				row.Status = "active"
			}
			if digits := phoneDigits(s.PhoneNumber); digits != "" {
				// html/template blocks tel: and sms: links unless marked safe;
				// these are built from digits and + only.
				row.PhoneURI, row.SMSURI = template.URL("tel:"+digits), template.URL("sms:"+digits)
			}
			if shift, ok := open[s.ID]; ok {
				d := shift.Duration(now)
				row.OnClock = true
				row.OnSince = shift.ClockIn.In(config.BusinessLocation(r.Context(), h.Location)).Format("3:04 PM")
				row.OnFor = formatDuration(d)
				row.Long = d >= services.LongShift
				data.StaffSummary.OnClock++
			}
			for _, t := range row.Tasks {
				if t.Status == domain.TaskTodo || t.Status == domain.TaskInProgress {
					row.OpenTasks++
				}
			}
			if row.Status == "active" {
				data.StaffSummary.Active++
				data.StaffSummary.OpenTasks += row.OpenTasks
				row.ToDo = staffToDo(s, payAllowed(r))
				if data.StaffCanManage && s.Email != "" && !s.CanSignIn {
					row.CanInvite, row.Invited = !s.Invited, s.Invited
				}
				// Someone who never signs in needs no email, so a missing
				// one alone doesn't keep them on the count.
				if n := len(row.ToDo); n > 1 || n == 1 && s.Email != "" {
					data.StaffSummary.ToDo++
				}
			} else {
				data.StaffSummary.Inactive++
			}
			data.Staff = append(data.Staff, row)
		}
	}

	q := r.URL.Query()
	data.StaffNotice = map[string]string{
		"added":      "Staff member added.",
		"updated":    "Changes saved.",
		"list_added": "List added. Anyone already here was skipped.",
		"deleted":    "Staff member deleted.",
		"hired":      "Hired and added to your staff. Set their pay, and invite them if they'll sign in.",
		"clock_in":   "Clocked in.",
		"clock_out":  "Clocked out.",
	}[q.Get("msg")]
	if n, ok := TaskNotices[q.Get("msg")]; ok {
		data.StaffNotice = n
	}
	data.StaffError = map[string]string{
		"clock_already_in": "They're already clocked in.",
		"clock_not_in":     "They aren't clocked in.",
		"clock_unknown":    "That staff member no longer exists.",
		"clock_failed":     "Something went wrong. Please try again.",
		"clock_bad":        "Something went wrong. Please try again.",
	}[q.Get("err")]
	if e, ok := TaskErrors[q.Get("err")]; ok {
		data.StaffError = e
	}

	if acct, ok := AccountFrom(r.Context()); ok {
		data.Account = accountBar(acct)
	}
	h.Renderer.OK(w, "staffs", data)
}

// staffToDo lists what is missing from a staff record. Pay is mentioned
// only to people who may see it.
func staffToDo(s domain.Staff, canPay bool) []render.StaffToDo {
	var out []render.StaffToDo
	add := func(missing bool, label, field string) {
		if missing {
			out = append(out, render.StaffToDo{Label: label, Href: fmt.Sprintf("/staffs/%d/edit#%s", s.ID, field)})
		}
	}
	add(s.PhoneNumber == "", "Add a phone number", "phoneNumber")
	add(s.Role == "", "Add a job role", "role")
	add(canPay && s.PayMissing, "Set their wage before running payroll", "wage")
	add(s.Email == "", "Add an email, if they will sign in", "email")
	return out
}

// openShifts loads who is clocked in; nil when unknown.
func (h *StaffsHandler) openShifts(r *http.Request) map[int]domain.TimeEntry {
	if h.Clock == nil {
		return nil
	}
	open, err := h.Clock.OpenShifts(r.Context(), workspaceID(r))
	if err != nil {
		log.Println("❌ OpenShifts error:", err)
		return nil
	}
	return open
}

// phoneDigits keeps a leading + and the digits, for tel: and sms: links.
// A 10-digit US number gets +1.
func phoneDigits(phone string) string {
	var b strings.Builder
	for i, r := range strings.TrimSpace(phone) {
		if (r >= '0' && r <= '9') || (r == '+' && i == 0) {
			b.WriteRune(r)
		}
	}
	d := b.String()
	if len(strings.TrimPrefix(d, "+")) < 3 {
		return ""
	}
	switch {
	case len(d) == 10 && !strings.HasPrefix(d, "+"):
		d = "+1" + d
	case len(d) == 11 && strings.HasPrefix(d, "1"):
		d = "+" + d
	}
	return d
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
	rows := TaskRows(tasks, time.Now(), config.BusinessLocation(r.Context(), h.Location))
	AttachTaskMedia(r, h.Tasks, rows)
	for _, row := range rows {
		if row.StaffID > 0 {
			out[row.StaffID] = append(out[row.StaffID], row)
		}
	}
	return out
}
