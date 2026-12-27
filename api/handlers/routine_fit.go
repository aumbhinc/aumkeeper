package handlers

import (
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// RoutineFitHandler checks a published week's crew against the routines
// that are on, and applies better times for recommended work with one tap,
// with undo (#1429). For owners and admins.
//
//	GET  /routines/fit                  the week, what doesn't fit and better times
//	POST /routines/fit/apply            use the suggested times
//	POST /routines/fit/undo/{batch}     put the times back
type RoutineFitHandler struct {
	Renderer *render.Renderer
	Service  *services.RoutineService // nil without a database
	Location *time.Location
}

func NewRoutineFitHandler(r *render.Renderer, s *services.RoutineService, loc *time.Location) *RoutineFitHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &RoutineFitHandler{Renderer: r, Service: s, Location: loc}
}

func (h *RoutineFitHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		serviceUnavailable(w, r)
		return
	}
	acct, _ := AccountFrom(r.Context())
	if acct.Workspace == nil || !acct.CanManageTeam() {
		if r.Method == http.MethodPost {
			http.Error(w, "Only owners and admins can change routines.", http.StatusForbidden)
			return
		}
		http.Redirect(w, r, "/myday", http.StatusSeeOther)
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
	}
	week := h.week(r)
	back := "/routines/fit?week=" + week.Format(time.DateOnly)
	switch r.Pattern {
	case "GET /routines/fit":
		h.show(w, r, acct, week)
	case "POST /routines/fit/apply":
		var picks []services.FitPick
		for _, v := range r.PostForm["move"] {
			if p, ok := services.ParseFitPick(v); ok {
				picks = append(picks, p)
			}
		}
		batch, _, err := h.Service.ApplyMoves(r.Context(), acct, week, picks)
		if err != nil {
			h.fail(w, r, back, err)
			return
		}
		http.Redirect(w, r, back+"&applied="+strconv.Itoa(batch), http.StatusSeeOther)
	case "POST /routines/fit/undo/{batch}":
		id, _ := strconv.Atoi(r.PathValue("batch"))
		n, left, err := h.Service.UndoMoves(r.Context(), acct, id)
		if err != nil {
			h.fail(w, r, back, err)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("%s&undone=%d-%d", back, n, left), http.StatusSeeOther)
	default:
		http.NotFound(w, r)
	}
}

var fitProblems = map[string]string{
	"nomoves": "Nothing was changed: these routines were changed since you looked, or may not be moved. Check the week again.",
	"missing": "Those times were not found.",
	"undone":  "Those times were already put back.",
	"failed":  "That didn't work. Please try again.",
}

func (h *RoutineFitHandler) fail(w http.ResponseWriter, r *http.Request, back string, err error) {
	key := "failed"
	switch {
	case errors.Is(err, services.ErrNoMoves):
		key = "nomoves"
	case errors.Is(err, services.ErrMovesMissing):
		key = "missing"
	case errors.Is(err, repository.ErrMovesUndone):
		key = "undone"
	default:
		log.Println("❌ routine fit:", err)
	}
	http.Redirect(w, r, back+"&err="+key, http.StatusSeeOther)
}

// week is the Monday of the week asked for, or of the coming week: the one
// tomorrow is in.
func (h *RoutineFitHandler) week(r *http.Request) time.Time {
	loc := config.BusinessLocation(r.Context(), h.Location)
	day := time.Now().In(loc).AddDate(0, 0, 1)
	if q := r.FormValue("week"); q != "" {
		if d, err := time.ParseInLocation(time.DateOnly, q, loc); err == nil {
			day = d
		}
	}
	return config.BusinessDate(services.WeekStart(day, loc), loc)
}

func weekLabel(start time.Time) string {
	end := start.AddDate(0, 0, 6)
	if start.Month() == end.Month() {
		return start.Format("Jan 2") + " – " + end.Format("2, 2006")
	}
	return start.Format("Jan 2") + " – " + end.Format("Jan 2, 2006")
}

// fitShiftName is "Tue, Dec 29, 10:00 PM to 6:00 AM".
func fitShiftName(s services.FitShift, loc *time.Location) string {
	return s.Begin.In(loc).Format("Mon, Jan 2, 3:04 PM") + " to " + s.End.In(loc).Format("3:04 PM")
}

func (h *RoutineFitHandler) show(w http.ResponseWriter, r *http.Request, acct domain.Account, week time.Time) {
	loc := config.BusinessLocation(r.Context(), h.Location)
	q := r.URL.Query()
	v := render.CrewFitView{Week: week.Format(time.DateOnly), WeekLabel: weekLabel(week),
		PrevWeek: week.AddDate(0, 0, -7).Format(time.DateOnly), NextWeek: week.AddDate(0, 0, 7).Format(time.DateOnly),
		Free: int(math.Round(services.FitFreeShare * 100)), Error: fitProblems[q.Get("err")]}
	if c := counts(q.Get("undone"), 2); c != nil {
		switch {
		case c[1] == 0:
			v.Notice = fmt.Sprintf("Put back: %s had their old times again.", routinesLabel(c[0]))
		default:
			v.Notice = fmt.Sprintf("Put back %s. %s kept the new time, because %s changed since or the old time is no longer safe for one person at night.",
				routinesLabel(c[0]), routinesLabel(c[1]), map[bool]string{true: "it was", false: "they were"}[c[1] == 1])
		}
	}
	if id, err := strconv.Atoi(q.Get("applied")); err == nil && id > 0 {
		b, err := h.Service.MoveBatch(r.Context(), acct, id)
		switch {
		case err != nil && !errors.Is(err, services.ErrMovesMissing):
			log.Println("❌ routine fit batch:", err)
		case err == nil && !b.Undone:
			v.Batch = b.ID
			v.Notice = fmt.Sprintf("New times saved for %s. The next rounds come at the new times.", routinesLabel(len(b.Moves)))
			for _, m := range b.Moves {
				v.Changed = append(v.Changed, render.FitMoveView{Title: m.Title, From: howOften(m.From), To: howOften(m.To)})
			}
		}
	}
	fit, err := h.Service.WeekFit(r.Context(), acct, week, true)
	switch {
	case err != nil:
		if v.Error = routineProblem(err); v.Error == "" {
			log.Println("❌ routine fit:", err)
			v.Error = "This can't be checked right now. Please refresh in a few seconds."
		}
	case !fit.Checked:
		v.Why = "Nothing to check for this week: it has no published shifts, no routine is on, or your shift times are missing."
	default:
		v.Checked, v.More, v.Alone, v.Cut = true, fit.More, fit.Alone, fit.Cut
		for _, s := range fit.Shifts {
			row := render.FitShiftView{Name: fitShiftName(s, loc), People: s.People}
			for _, c := range s.Conflicts {
				row.Conflicts = append(row.Conflicts, render.LoadConflict{At: c.At.In(loc).Format("Mon 3:04 PM"), Title: c.Title, Why: c.Why, Required: c.Required})
			}
			v.Shifts = append(v.Shifts, row)
		}
		for _, m := range fit.Moves {
			v.Moves = append(v.Moves, render.FitMoveView{Pick: services.FitPick{ID: m.ID, From: m.From, To: m.To}.String(), Title: m.Title, From: howOften(m.From), To: howOften(m.To)})
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.OK(w, "routine_fit", &render.RenderData{Title: "Can this week's crew do it?", Description: "The published schedule against your routines", Page: "routines", Account: accountFor(r), Fit: v})
}

func routinesLabel(n int) string {
	if n == 1 {
		return "1 routine"
	}
	return strconv.Itoa(n) + " routines"
}

// WithRoutines adds the routines check to a published week (#1429).
func (h *ScheduleHandler) WithRoutines(s *services.RoutineService) *ScheduleHandler {
	h.Routines = s
	return h
}

// routineFit is the one notice a published week gets when its crew can't do
// the routines that are on. It never blocks a publish, and it never stays
// silent when the check fails: not checked is not the same as fine.
func (h *ScheduleHandler) routineFit(r *http.Request, v *render.ScheduleView, start time.Time, loc *time.Location) {
	acct, ok := AccountFrom(r.Context())
	if h.Routines == nil || !ok || acct.Workspace == nil || !acct.CanManageTeam() || v.Shifts-v.Drafts <= 0 {
		return
	}
	url := "/routines/fit?week=" + config.BusinessDate(start, loc).Format(time.DateOnly)
	fit, err := h.Routines.WeekFit(r.Context(), acct, config.BusinessDate(start, loc), false)
	if err != nil {
		log.Println("❌ schedule routine fit:", err)
		v.RoutineFit = &render.RoutineFitNotice{Failed: true, URL: url}
		return
	}
	if !fit.Checked || fit.Fits() {
		return
	}
	n := &render.RoutineFitNotice{Shifts: len(fit.Shifts), More: fit.More, URL: url}
	for _, s := range fit.Shifts {
		if len(n.Lines) == 3 {
			break
		}
		line := fitShiftName(s, loc) + ": "
		if s.People == 0 {
			line += "nobody is planned"
		} else {
			line += fmt.Sprintf("%d %s, %s don't fit", s.People, map[bool]string{true: "person", false: "people"}[s.People == 1], routinesLabel(len(s.Conflicts)))
			if len(s.Conflicts) == 1 {
				line = strings.TrimSuffix(line, " don't fit") + " doesn't fit"
			}
		}
		n.Lines = append(n.Lines, line)
	}
	v.RoutineFit = n
}
