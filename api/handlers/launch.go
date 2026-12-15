package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// LaunchHandler serves the seven-day launch guide (#387):
//
//	GET  /launch                       the guide
//	POST /launch/start                 make the seven tasks (owners and admins)
//	POST /launch/resume                move days not done to today onward
//	POST /launch/days/{day}/notes      save a day's notes
//	POST /launch/days/{day}/action     done or reopen a day
//	POST /launch/review                record the outcome and decision (owners and admins)
//
// It never sends a message to anyone. Each day is a task on the board.
type LaunchHandler struct {
	Renderer *render.Renderer
	Launch   *services.LaunchService // nil when no database is configured
}

func NewLaunchHandler(r *render.Renderer, launch *services.LaunchService) *LaunchHandler {
	return &LaunchHandler{Renderer: r, Launch: launch}
}

var launchNotices = map[string]string{
	"started":  "Your seven-day launch is on the task board. AumKeeper does not contact anyone for you.",
	"resumed":  "Your unfinished days are moved to today and the days after it.",
	"nothing":  "Nothing to move: no day is behind.",
	"notes":    "Notes saved.",
	"done":     "Day marked done.",
	"reopened": "Day reopened. Later days wait for it again.",
	"reviewed": "Weekly review recorded.",
}

var launchErrors = map[string]string{
	"forbidden":  "Only owners and admins can do that.",
	"blocked":    "Finish the earlier days first.",
	"missing":    "That day's task was deleted from the board. Start again to restore it.",
	"closed":     "This launch week is already reviewed.",
	"unfinished": "Finish all seven days before the weekly review.",
	"reviewed":   "The weekly review was already recorded, so nothing changed.",
	"invalid":    "Check what you entered. Notes can be up to 2,000 characters; the outcome is required.",
	"cancelled":  "That day was cancelled on the board. Restore it here, then finish it.",
	"submitted":  "Sent for check. A manager must approve that day on the task board before the next one opens.",
	"closedtask": "That day's task is already closed on the board. Restore it first.",
	"failed":     "Something went wrong. Please try again.",
}

func (h *LaunchHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() {
		http.Error(w, "Sign in to a workspace to use the launch guide.", http.StatusForbidden)
		return
	}
	if h.Launch == nil {
		http.Error(w, "The launch guide needs the database.", http.StatusServiceUnavailable)
		return
	}
	// Anyone in the workspace may read the guide. Changing it (days, notes,
	// dates, review) is for owners and admins, like the task board's own
	// rule for tasks nobody is assigned to.
	if r.Pattern != "GET /launch" && !acct.CanManageTeam() {
		http.Error(w, "Only owners and admins can change the launch guide.", http.StatusForbidden)
		return
	}
	switch r.Pattern {
	case "GET /launch":
		h.show(w, r, acct)
	case "POST /launch/start":
		h.start(w, r, acct)
	case "POST /launch/resume":
		h.resume(w, r)
	case "POST /launch/days/{day}/notes":
		h.notes(w, r)
	case "POST /launch/days/{day}/action":
		h.action(w, r)
	case "POST /launch/review":
		h.review(w, r, acct)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func launchBack(w http.ResponseWriter, r *http.Request, key, value, anchor string) {
	to := "/launch"
	if key != "" {
		to += "?" + key + "=" + value
	}
	http.Redirect(w, r, to+anchor, http.StatusSeeOther)
}

// launchFail redirects with the message for err.
func launchFail(w http.ResponseWriter, r *http.Request, err error) {
	code := "failed"
	switch {
	case errors.Is(err, repository.ErrLaunchForbidden):
		code = "forbidden"
	case errors.Is(err, services.ErrLaunchBlocked):
		code = "blocked"
	case errors.Is(err, repository.ErrNotFound), errors.Is(err, services.ErrTaskNotFound):
		code = "missing"
	case errors.Is(err, services.ErrLaunchCancelled):
		code = "cancelled"
	case errors.Is(err, services.ErrLaunchSubmitted):
		code = "submitted"
	case errors.Is(err, services.ErrTaskClosed):
		code = "closedtask"
	case errors.Is(err, services.ErrLaunchClosed):
		code = "closed"
	case errors.Is(err, repository.ErrLaunchUnfinished):
		code = "unfinished"
	case errors.Is(err, repository.ErrLaunchReviewed):
		code = "reviewed"
	case errors.Is(err, services.ErrInvalidInput):
		code = "invalid"
	default:
		log.Println("❌ Launch guide error:", err)
	}
	launchBack(w, r, "err", code, "")
}

func (h *LaunchHandler) show(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	q := r.URL.Query()
	v := render.LaunchView{
		Notice:    launchNotices[q.Get("msg")],
		Error:     launchErrors[q.Get("err")],
		CanManage: acct.CanManageTeam(),
		Timezone:  config.BusinessLocation(r.Context(), time.UTC).String(),
	}
	plan, err := h.Launch.Overview(r.Context(), acct.Workspace.ID)
	if err != nil {
		log.Println("❌ Launch guide overview:", err)
		v.Unavailable = true
	} else {
		fillLaunchView(&v, plan)
	}
	h.Renderer.OK(w, "launch_guide", &render.RenderData{
		Account:     accountFor(r),
		Title:       "Seven-day launch",
		Description: "A guided week from audience to results",
		Page:        "launch_guide",
		Launch:      v,
	})
}

func fillLaunchView(v *render.LaunchView, p services.LaunchPlanView) {
	v.Today = p.Today.Format("Mon, Jan 2")
	v.Total = domain.LaunchDays
	v.Started = p.Started
	if !p.Started {
		return
	}
	v.Done, v.Next, v.Late, v.Missing = p.Done, p.Next, p.Late, p.Missing
	g := p.Guide
	locked := g.Reviewed()
	canManage := v.CanManage
	for _, d := range p.Days {
		row := render.LaunchDayRow{
			Day: d.Info.Day, Title: d.Info.Title, Task: d.Info.Task, Prompt: d.Info.Prompt,
			Link: d.Info.Link, LinkLabel: d.Info.LinkLabel,
			Due: d.Due.Format("Mon, Jan 2"), State: d.State, Late: d.Late, IsToday: d.IsToday,
			BlockedBy: d.BlockedBy, Notes: d.Step.Notes, Locked: locked,
			Manage:    canManage,
			CanFinish: canManage && !locked && d.State == services.LaunchDayNext,
			CanReopen: canManage && !locked && (d.State == services.LaunchDayDone || d.State == services.LaunchDayCancelled),
		}
		if d.BlockedBy > 0 {
			row.BlockedByTitle = domain.LaunchSteps[d.BlockedBy-1].Title
		}
		if d.Info.Day == p.Next {
			v.NextTitle = d.Info.Title
		}
		v.Days = append(v.Days, row)
	}
	v.ReviewReady = p.ReviewReady
	v.Reviewed = locked
	switch {
	case locked:
		v.Outcome, v.Decision, v.DecisionNote = g.Outcome, g.Decision, g.DecisionNote
		v.DecisionLabel = map[string]string{
			domain.LaunchContinue: "Continue", domain.LaunchChange: "Change", domain.LaunchStop: "Stop",
		}[g.Decision]
		if g.ReviewedAt != nil {
			v.ReviewedOn = g.ReviewedAt.Format("Jan 2, 2006")
		}
		v.FollowUp = g.ReviewTaskID != 0
	case p.ReviewReady:
		// Start from the day seven results the member already wrote.
		v.Outcome = p.Days[domain.LaunchDays-1].Step.Notes
	}
}

func (h *LaunchHandler) start(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	if err := h.Launch.Start(r.Context(), acct.Workspace.ID, acct.User.ID); err != nil {
		launchFail(w, r, err)
		return
	}
	launchBack(w, r, "msg", "started", "")
}

func (h *LaunchHandler) resume(w http.ResponseWriter, r *http.Request) {
	n, err := h.Launch.Resume(r.Context(), workspaceID(r))
	switch {
	case err != nil:
		launchFail(w, r, err)
	case n == 0:
		launchBack(w, r, "msg", "nothing", "")
	default:
		launchBack(w, r, "msg", "resumed", "")
	}
}

func (h *LaunchHandler) notes(w http.ResponseWriter, r *http.Request) {
	day, _ := strconv.Atoi(r.PathValue("day"))
	if err := h.Launch.SaveNotes(r.Context(), workspaceID(r), day, r.PostFormValue("notes")); err != nil {
		launchFail(w, r, err)
		return
	}
	launchBack(w, r, "msg", "notes", "#day-"+strconv.Itoa(day))
}

func (h *LaunchHandler) action(w http.ResponseWriter, r *http.Request) {
	day, _ := strconv.Atoi(r.PathValue("day"))
	var err error
	var msg string
	switch r.PostFormValue("action") {
	case "done":
		err, msg = h.Launch.Finish(r.Context(), workspaceID(r), day), "done"
	case "reopen":
		err, msg = h.Launch.Reopen(r.Context(), workspaceID(r), day), "reopened"
	default:
		err = services.ErrInvalidInput
	}
	if err != nil {
		launchFail(w, r, err)
		return
	}
	launchBack(w, r, "msg", msg, "")
}

func (h *LaunchHandler) review(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	err := h.Launch.Review(r.Context(), acct.Workspace.ID, acct.User.ID,
		r.PostFormValue("outcome"), r.PostFormValue("decision"), r.PostFormValue("note"))
	if err != nil {
		launchFail(w, r, err)
		return
	}
	launchBack(w, r, "msg", "reviewed", "")
}
