package handlers

import (
	"aumkeeper/internal/currency"
	"log"
	"net/http"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// StaffReviewHandler serves GET /staff/review?week=YYYY-MM-DD: the weekly
// staff review for owners and admins (#430). It only reads.
type StaffReviewHandler struct {
	Renderer   *render.Renderer
	Schedule   *services.ScheduleService
	Clock      *services.TimeClockService
	Checklists *services.ChecklistService // optional
	Tasks      *services.TaskService      // optional
	Location   *time.Location
	Now        func() time.Time
}

func NewStaffReviewHandler(r *render.Renderer, schedule *services.ScheduleService, clock *services.TimeClockService,
	checklists *services.ChecklistService, tasks *services.TaskService, loc *time.Location) *StaffReviewHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &StaffReviewHandler{Renderer: r, Schedule: schedule, Clock: clock, Checklists: checklists, Tasks: tasks, Location: loc, Now: time.Now}
}

func (h *StaffReviewHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	// The review shows labor cost from wages and links to hour corrections,
	// so it is for the people who run payroll.
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManagePay() {
		http.Error(w, "Only the workspace owner or an admin can see the weekly staff review.", http.StatusForbidden)
		return
	}

	loc := config.BusinessLocation(r.Context(), h.Location)
	now := h.Now()
	day := now.In(loc)
	if q := r.URL.Query().Get("week"); q != "" {
		d, err := time.ParseInLocation(time.DateOnly, q, loc)
		if err != nil {
			http.Error(w, "week must be a date like 2026-12-07", http.StatusBadRequest)
			return
		}
		day = d
	}
	start := services.WeekStart(day, loc)
	firstDate := config.BusinessDate(start, loc)
	end := config.BusinessDayStart(firstDate.AddDate(0, 0, 7), loc)
	ws := workspaceID(r)

	v := render.StaffReviewView{
		Range:    weekRange(start),
		Week:     start.Format(time.DateOnly),
		PrevWeek: start.AddDate(0, 0, -7).Format(time.DateOnly),
		NextWeek: start.AddDate(0, 0, 7).Format(time.DateOnly),
		ThisWeek: services.WeekStart(now, loc).Format(time.DateOnly),
		Timezone: loc.String(),
	}

	in := services.StaffReviewInput{Start: start, Loc: loc, Now: now}
	if err := h.load(r, ws, start, end, now, loc, &in); err != nil {
		log.Println("❌ Staff review error:", err)
		v.Unavailable = true
	}
	if h.Checklists == nil {
		v.ChecklistsUnavailable = true
	} else {
		today := config.BusinessDate(now, loc)
		for d := range in.Checklists {
			date := firstDate.AddDate(0, 0, d)
			if date.After(today) {
				break
			}
			lists, err := h.Checklists.ForDay(r.Context(), ws, date)
			if err != nil {
				log.Println("❌ Staff review checklists:", err)
				v.ChecklistsUnavailable = true
				break
			}
			in.Checklists[d] = lists
		}
	}
	if h.Tasks == nil {
		v.TasksUnavailable = true
	} else if tasks, err := h.Tasks.ListTasks(r.Context(), ws, repository.TaskFilter{DoneSince: start}); err != nil {
		log.Println("❌ Staff review tasks:", err)
		v.TasksUnavailable = true
	} else {
		in.Tasks = tasks
	}

	if !v.Unavailable {
		fillStaffReview(&v, services.BuildStaffReview(in), acct)
	}
	h.Renderer.OK(w, "staff_review", &render.RenderData{
		Account:     accountFor(r),
		Title:       "Weekly review",
		Description: "What to fix and whom to coach this week",
		Page:        "staff_review",
		StaffReview: v,
	})
}

// load reads the team, the schedule and the punches; without them there is
// no review.
func (h *StaffReviewHandler) load(r *http.Request, ws int, start, end, now time.Time, loc *time.Location, in *services.StaffReviewInput) error {
	if h.Schedule == nil || h.Clock == nil {
		return errNoReviewData
	}
	team, err := h.Schedule.Team(r.Context(), ws)
	if err != nil {
		return err
	}
	in.Staff = team
	wk, err := h.Schedule.Week(r.Context(), ws, start, loc, team, false)
	if err != nil {
		return err
	}
	for _, d := range wk.Days {
		in.Shifts = append(in.Shifts, d.Shifts...)
	}
	// Just after midnight on Monday the people at work are on Sunday's shifts.
	from := start
	if !now.Before(start) && now.Before(end) {
		last, err := h.Schedule.Week(r.Context(), ws, services.WeekStart(start.Add(-time.Hour), loc), loc, team, false)
		if err != nil {
			return err
		}
		for _, d := range last.Days {
			for _, sh := range d.Shifts {
				if sh.End.After(now) {
					in.Overnight = append(in.Overnight, sh)
					if sh.Start.Before(from) {
						from = sh.Start
					}
				}
			}
		}
	}
	// Someone due at 11:30 on Sunday night may clock in after midnight.
	to := end
	for _, sh := range in.Shifts {
		if sh.End.After(to) {
			to = sh.End
		}
	}
	in.Entries, err = h.Clock.Shifts(r.Context(), ws, from, to)
	return err
}

type reviewError string

func (e reviewError) Error() string { return string(e) }

const errNoReviewData = reviewError("staff review needs the schedule and time clock")

func fillStaffReview(v *render.StaffReviewView, rv services.StaffReview, acct domain.Account) {
	pay := acct.CanManagePay()
	money := currency.For("")
	if acct.Workspace != nil {
		money = currency.For(acct.Workspace.Currency)
	}
	v.SchedulePublished, v.Drafts, v.ChecklistsSetUp = rv.SchedulePublished, rv.Drafts, rv.ChecklistsSetUp
	v.Scheduled, v.Worked, v.Approved = hours(rv.Scheduled), hours(rv.Worked), hours(rv.Approved)
	v.TasksDue, v.TasksDone = rv.TasksDue, rv.TasksDone
	if pay && rv.Cost > 0 {
		v.Cost = money.Format(rv.Cost)
	}
	for _, e := range rv.Exceptions {
		v.Exceptions = append(v.Exceptions, render.ReviewExceptionView{
			Kind: e.Kind, Who: e.Who, What: e.What, Link: e.Link,
		})
	}
	for _, row := range rv.Rows {
		rr := render.StaffReviewRowView{
			Name:      row.Name,
			Scheduled: hours(row.Scheduled), Worked: hours(row.Worked), Approved: hours(row.Approved),
			HasSchedule: row.HasSchedule, HasPunches: row.HasPunches, Unapproved: row.Unapproved,
			TasksDue: row.TasksDue, TasksDone: row.TasksDone, TasksLate: row.TasksLate, DoneOther: row.DoneOther,
			Exceptions: row.Exceptions, NoActivity: row.NoActivity(),
		}
		if pay && row.Cost > 0 {
			rr.Cost = money.Format(row.Cost)
		}
		v.Rows = append(v.Rows, rr)
	}
	for _, d := range rv.Days {
		v.Days = append(v.Days, render.ChecklistDayView{
			Label: d.Date.Format("Mon 2"), State: d.State, Done: d.Done, Total: d.Total, Incomplete: d.Incomplete,
		})
	}
}
