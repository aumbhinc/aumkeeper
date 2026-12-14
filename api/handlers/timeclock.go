package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// TimeClockHandler serves GET /timeclock (the board) and POST /timeclock
// (form fields: staff_id, action=in|out).
type TimeClockHandler struct {
	Renderer *render.Renderer
	location *time.Location
	Service  *services.TimeClockService // nil when no database is configured
}

func NewTimeClockHandler(r *render.Renderer, svc *services.TimeClockService) *TimeClockHandler {
	return &TimeClockHandler{Renderer: r, Service: svc, location: config.Location()}
}

// Result codes passed through the redirect, mapped to fixed messages so the
// page never echoes arbitrary query text.
var (
	timeclockNotices = map[string]string{
		"in":  "Clocked in.",
		"out": "Clocked out.",
	}
	timeclockErrors = map[string]string{
		"already_in": services.ErrAlreadyClockedIn.Error() + ".",
		"not_in":     services.ErrNotClockedIn.Error() + ".",
		"unknown":    services.ErrUnknownStaff.Error() + ".",
		"bad":        "Select a staff member, then Clock In or Clock Out.",
		"failed":     "Could not save that. Please try again.",
		"self":       "Only owners and admins can clock other people in or out. Clock yourself in or out from My day.",
	}
)

func (h *TimeClockHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.show(w, r)
	case http.MethodPost:
		h.act(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *TimeClockHandler) show(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	view := render.TimeClockView{
		TimeZone: config.BusinessLocation(r.Context(), h.location).String(),
		Notice:   timeclockNotices[q.Get("msg")],
		Error:    timeclockErrors[q.Get("err")],
	}
	view.SelectedID, _ = strconv.Atoi(q.Get("staff"))
	view.CanClock = canManage(r)

	if h.Service == nil {
		view.Unavailable = true
	} else if board, err := h.Service.Board(r.Context(), workspaceID(r)); err != nil {
		log.Println("❌ TimeClock board error:", err)
		view.Unavailable = true
	} else {
		for _, s := range board.Staff {
			row := render.TimeClockRow{ID: s.StaffID, Name: s.Name, Role: s.Role}
			if s.OpenShift != nil {
				row.OnClock = true
				row.SinceISO = iso(s.OpenShift.ClockIn)
			}
			view.Staff = append(view.Staff, row)
		}
		for _, e := range board.Recent {
			entry := render.TimeClockLog{Name: e.StaffName, InISO: iso(e.ClockIn)}
			if e.ClockOut != nil {
				entry.OutISO = iso(*e.ClockOut)
				entry.Duration = formatDuration(e.Duration(time.Now()))
			}
			view.Recent = append(view.Recent, entry)
		}
	}

	h.Renderer.OK(w, "timeclock", &render.RenderData{
		Account:     accountFor(r),
		Title:       "Timeclock",
		Description: "Clock staff in and out",
		Page:        "timeclock",
		TimeClock:   view,
	})
}

func (h *TimeClockHandler) act(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		http.Error(w, "DB not configured", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.redirect(w, r, 0, "", "bad")
		return
	}
	// Hours feed payroll, so only owners and admins may clock other
	// people. Members clock themselves from My day (issue 701).
	if !canManage(r) {
		h.redirect(w, r, 0, "", "self")
		return
	}
	staffID, err := strconv.Atoi(r.PostFormValue("staff_id"))
	if err != nil || staffID <= 0 {
		h.redirect(w, r, 0, "", "bad")
		return
	}

	action := r.PostFormValue("action")
	switch action {
	case "in":
		_, err = h.Service.ClockIn(r.Context(), workspaceID(r), staffID)
	case "out":
		_, err = h.Service.ClockOut(r.Context(), workspaceID(r), staffID)
	default:
		h.redirect(w, r, staffID, "", "bad")
		return
	}

	switch {
	case err == nil:
		log.Printf("⏱️ staff id=%d clocked %s", staffID, action)
		h.redirect(w, r, staffID, action, "")
	case errors.Is(err, services.ErrAlreadyClockedIn):
		h.redirect(w, r, staffID, "", "already_in")
	case errors.Is(err, services.ErrNotClockedIn):
		h.redirect(w, r, staffID, "", "not_in")
	case errors.Is(err, services.ErrUnknownStaff):
		h.redirect(w, r, 0, "", "unknown")
	default:
		log.Println("❌ TimeClock action error:", err)
		h.redirect(w, r, staffID, "", "failed")
	}
}

func (h *TimeClockHandler) redirect(w http.ResponseWriter, r *http.Request, staffID int, msg, errCode string) {
	// A form elsewhere (the staff page) can ask to come back to itself.
	if next := safeNext(r.PostFormValue("next"), ""); next != "" {
		key, value := "msg", "clock_"+msg
		if errCode != "" {
			key, value = "err", "clock_"+errCode
		}
		http.Redirect(w, r, withParam(next, key, value, staffID), http.StatusSeeOther)
		return
	}
	q := url.Values{}
	if staffID > 0 {
		q.Set("staff", strconv.Itoa(staffID))
	}
	if msg != "" {
		q.Set("msg", msg)
	}
	if errCode != "" {
		q.Set("err", errCode)
	}
	target := "/timeclock"
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// formatDuration renders a shift length as "7h 05m" (or "12m" under an hour).
func formatDuration(d time.Duration) string {
	d = d.Round(time.Minute)
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	if h == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh %02dm", h, m)
}
