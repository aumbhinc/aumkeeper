package handlers

import (
	"errors"
	"log"
	"net/http"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// MyDayHandler serves /myday: what one team member needs today (their
// clock, their tasks, work sent back), and for owners and admins, work
// waiting to be checked. POST /myday/clock clocks the person in or out.
type MyDayHandler struct {
	Renderer *render.Renderer
	Service  *services.MyDayService // nil without a database
	Tasks    *services.TaskService
	Location *time.Location
	// Checklists, when set, shows today's daily checklists.
	Checklists *services.ChecklistService
	// Schedule, when set, shows the person's next published shifts.
	Schedule *services.ScheduleService
	// Routines, when set, shows the rounds due now.
	Routines *services.RoutineService
}

// WithRoutines shows the rounds due now on My Day.
func (h *MyDayHandler) WithRoutines(s *services.RoutineService) *MyDayHandler {
	h.Routines = s
	return h
}

// WithSchedule shows the person's upcoming shifts on My Day.
func (h *MyDayHandler) WithSchedule(s *services.ScheduleService) *MyDayHandler {
	h.Schedule = s
	return h
}

// WithChecklists shows today's daily checklists on My Day.
func (h *MyDayHandler) WithChecklists(c *services.ChecklistService) *MyDayHandler {
	h.Checklists = c
	return h
}

func NewMyDayHandler(r *render.Renderer, svc *services.MyDayService, tasks *services.TaskService, loc *time.Location) *MyDayHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &MyDayHandler{Renderer: r, Service: svc, Tasks: tasks, Location: loc}
}

var myDayNotices = map[string]string{
	"in":  "You're clocked in.",
	"out": "You're clocked out. Thanks!",
	// After a PIN sign-in on a store device.
	"store_hi":         "You're signed in. Tap Done when you're finished.",
	"store_pin":        "Your new PIN is saved.",
	"handed_off":       "Handed off. It stays on My Day until someone resolves it.",
	"handoff_dup":      "That step is already handed off and waiting for the next shift.",
	"handoff_resolved": "Handoff resolved.",
	"round_done":       "Round recorded.",
	"round_flagged":    "Round recorded. A reading is outside its limit: follow the steps and tell your lead now.",
	"round_check":      "Round recorded. A manager will check it.",
	"reported":         "Reported. Follow the steps in the new round below.",
}

var myDayErrors = map[string]string{
	"norecord":        "Your login isn't linked to a staff record yet. Ask an owner to add you on the Staff page with this email address.",
	"already":         "You were already clocked in.",
	"notin":           "You weren't clocked in.",
	"inactive":        "You're marked inactive, so you can't clock in. Ask an owner to change you back to Active on the Staff page.",
	"failed":          "That didn't work. Please try again.",
	"checklist":       "That checklist item was changed or removed. Here is the current list.",
	"handoff_note":    "Write a note of 1 to 280 characters so the next shift knows what to do.",
	"handoff_done":    "That step is already ticked for today, so there is nothing to hand off.",
	"handoff_missing": "That handoff was already resolved.",
	"round_closed":    "Someone already finished that round, or the next one has started.",
	"round_not_yours": "That round belongs to another role or shift. Clock in first if your shift has started.",
	"round_missing":   "That round no longer exists.",
	"report_text":     "Say what happened, in up to 1,000 characters.",
	"report_none":     "Nothing is set up for that yet. Tell a manager.",
}

func (h *MyDayHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/myday" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		h.show(w, r)
	case r.URL.Path == "/myday/clock" && r.Method == http.MethodPost:
		h.clock(w, r)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *MyDayHandler) show(w http.ResponseWriter, r *http.Request) {
	data := &render.RenderData{Title: "My day", Description: "Your shift and tasks today", Page: "myday"}
	v := &data.MyDay
	q := r.URL.Query()
	v.Notice, v.Error, v.Next = myDayNotices[q.Get("msg")], myDayErrors[q.Get("err")], "/myday"
	if e := TaskErrors[q.Get("err")]; e != "" {
		v.Error = e
	}
	if n := TaskNotices[q.Get("msg")]; n != "" {
		v.Notice = n
	}
	now := time.Now().In(config.BusinessLocation(r.Context(), h.Location))
	v.Date = now.Format("Monday, January 2")
	acct, ok := AccountFrom(r.Context())
	if ok && q.Get("msg") == "joined" && acct.Workspace != nil {
		v.Notice = "Welcome to " + acct.Workspace.Name + ". Here's your day."
	}
	if h.Service == nil || !ok {
		v.Unavailable = true
		data.Account = accountFor(r)
		h.Renderer.OK(w, "myday", data)
		return
	}
	v.CanManage = acct.CanManageTeam()
	if h.Checklists != nil {
		if lists, err := h.Checklists.ForToday(r.Context(), acct); err != nil {
			log.Println("❌ MyDay checklists:", err)
		} else {
			v.Checklists = ChecklistCards(lists, config.BusinessLocation(r.Context(), h.Location))
		}
		if handoffs, err := h.Checklists.Handoffs(r.Context(), acct); err != nil {
			log.Println("❌ MyDay handoffs:", err)
		} else {
			v.Handoffs = HandoffCards(handoffs, config.BusinessLocation(r.Context(), h.Location))
		}
	}
	attachRounds(r, h.Routines, acct, v)
	d, err := h.Service.Day(r.Context(), acct)
	if err != nil {
		log.Println("❌ MyDay error:", err)
		v.Unavailable = true
		data.Account = accountFor(r)
		h.Renderer.OK(w, "myday", data)
		return
	}
	v.HasRecord, v.Name, v.Role, v.OnClock = d.HasRecord, d.Name, d.Role, d.OnClock
	if h.Schedule != nil && d.HasRecord {
		loc := config.BusinessLocation(r.Context(), h.Location)
		if shifts, err := h.Schedule.Upcoming(r.Context(), acct.Workspace.ID, d.StaffID, 7); err != nil {
			log.Println("❌ MyDay shifts:", err)
		} else {
			for _, sh := range shifts {
				chip := shiftChip(sh, loc)
				chip.Now = !sh.Start.After(now)
				v.Shifts = append(v.Shifts, chip)
			}
			// Upcoming leaves out finished shifts, so ask about today itself.
			on, err := h.Schedule.WorksBetween(r.Context(), acct.Workspace.ID, d.StaffID,
				config.BusinessDayStart(d.Today, loc), config.BusinessDayStart(d.Today.AddDate(0, 0, 1), loc))
			if err != nil {
				log.Println("❌ MyDay shift today:", err)
			}
			v.NoShiftToday = err == nil && !on
		}
	}
	if d.OnClock {
		v.Since, v.SinceISO = d.Since.In(config.BusinessLocation(r.Context(), h.Location)).Format("3:04 PM"), iso(d.Since)
	}
	v.Tasks = TaskRows(d.Tasks, now, config.BusinessLocation(r.Context(), h.Location))
	for _, t := range d.Tasks {
		if t.Overdue(d.Today) {
			v.Overdue++
		}
		if t.SentBack() {
			v.SentBack++
		}
	}
	if len(v.Tasks) > 0 {
		next := v.Tasks[0]
		v.NextTask = &next
	}
	v.StaleSince = staleSince(d.OnClock, d.Since, d.Today, config.BusinessLocation(r.Context(), h.Location))
	v.ToCheck = TaskRows(d.ToCheck, now, config.BusinessLocation(r.Context(), h.Location))
	if h.Tasks != nil {
		AttachTaskMedia(r, h.Tasks, v.Tasks)
		MarkTaskPermissions(r, h.Tasks, v.Tasks)
		MarkTaskPermissions(r, h.Tasks, v.ToCheck)
		for _, rows := range [][]render.TaskRow{v.Tasks, v.ToCheck} {
			if err := AttachTaskIssues(r, h.Tasks, rows); err != nil {
				log.Println("❌ MyDay task issues:", err)
			}
			if err := AttachTaskComments(r, h.Tasks, rows, config.BusinessLocation(r.Context(), h.Location)); err != nil {
				log.Println("❌ MyDay task comments:", err)
			}
		}
	}
	data.Account = accountFor(r)
	h.Renderer.OK(w, "myday", data)
}

func (h *MyDayHandler) clock(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		http.Error(w, "Unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	acct, _ := AccountFrom(r.Context())
	in := r.PostFormValue("action") == "in"
	err := h.Service.Clock(r.Context(), acct, in)
	switch {
	case errors.Is(err, services.ErrNoStaffRecord):
		http.Redirect(w, r, "/myday?err=norecord", http.StatusSeeOther)
	case errors.Is(err, services.ErrAlreadyClockedIn):
		http.Redirect(w, r, "/myday?err=already", http.StatusSeeOther)
	case errors.Is(err, services.ErrStaffInactive):
		http.Redirect(w, r, "/myday?err=inactive", http.StatusSeeOther)
	case errors.Is(err, services.ErrNotClockedIn):
		http.Redirect(w, r, "/myday?err=notin", http.StatusSeeOther)
	case err != nil:
		log.Println("❌ MyDay clock error:", err)
		http.Redirect(w, r, "/myday?err=failed", http.StatusSeeOther)
	case in:
		http.Redirect(w, r, "/myday?msg=in", http.StatusSeeOther)
	default:
		http.Redirect(w, r, "/myday?msg=out", http.StatusSeeOther)
	}
}

// staleSince names the day someone is still clocked in from, when that is
// an earlier day than today. A clock-in from today is not stale.
func staleSince(onClock bool, since, today time.Time, loc *time.Location) string {
	if !onClock || since.IsZero() {
		return ""
	}
	day := config.BusinessDate(since, loc)
	if !day.Before(today) {
		return ""
	}
	return day.Format("Mon, Jan 2")
}
