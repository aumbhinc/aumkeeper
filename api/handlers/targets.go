package handlers

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// TargetsHandler serves targets (#465):
//
//	GET  /targets                  targets against the real figures
//	POST /targets                  set a draft target (owners and admins)
//	POST /targets/{id}/approve     approve a draft
//	POST /targets/{id}/revise      change an approved target, with a reason
//
// The actual is never entered here: it is read from the executive report's
// figures for the target's period.
type TargetsHandler struct {
	Renderer *render.Renderer
	Targets  *services.TargetService // nil when no database is configured
}

func NewTargetsHandler(r *render.Renderer, t *services.TargetService) *TargetsHandler {
	return &TargetsHandler{Renderer: r, Targets: t}
}

var targetNotices = map[string]string{
	"saved":    "Target saved as a draft. Approve it when you are ready to hold yourself to it.",
	"approved": "Target approved.",
	"revised":  "Target changed. The old and new values and your reason are recorded.",
}

var targetErrors = map[string]string{
	"forbidden": "Only owners and admins can change targets.",
	"invalid":   "Check what you entered. Pick a measure, give a target above zero and dates such as 2026-12-31. A reason is needed to change an approved target.",
	"money":     "The amount couldn't be read, so nothing was saved. Enter it in your business's own currency, without another currency's symbol.",
	"range":     "Choose a start date on or before the end date, at most a year apart.",
	"approved":  "That target is already approved, so saving did not change it. Use Change target to revise it.",
	"owner":     "The owner must be someone in this workspace.",
	"missing":   "That target was not found.",
	"draft":     "Only an approved target is changed this way. Save the draft again to edit it.",
	"unchanged": "Nothing changed: enter a different target or budget.",
	"failed":    "Something went wrong. Please try again.",
}

func (h *TargetsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() {
		http.Error(w, "Sign in to a workspace to use targets.", http.StatusForbidden)
		return
	}
	if h.Targets == nil {
		http.Error(w, "Targets need the database.", http.StatusServiceUnavailable)
		return
	}
	// Targets show sales and collections, which members don't see on the
	// executive report either (#547). Owners and admins read and set them.
	if !acct.CanManageTeam() {
		http.Error(w, "Only owners and admins can use targets.", http.StatusForbidden)
		return
	}
	switch r.Pattern {
	case "GET /targets":
		h.show(w, r, acct)
	case "POST /targets":
		h.save(w, r, acct)
	case "POST /targets/{id}/approve":
		h.approve(w, r, acct)
	case "POST /targets/{id}/revise":
		h.revise(w, r, acct)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func targetBack(w http.ResponseWriter, r *http.Request, key, value string) {
	to := "/targets"
	if key != "" {
		to += "?" + key + "=" + value
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func targetFail(w http.ResponseWriter, r *http.Request, err error) {
	code := "failed"
	switch {
	case errors.Is(err, repository.ErrTargetForbidden):
		code = "forbidden"
	case errors.Is(err, services.ErrInvalidInput):
		code = "invalid"
	case errors.Is(err, services.ErrReportRange):
		code = "range"
	case errors.Is(err, repository.ErrTargetApproved):
		code = "approved"
	case errors.Is(err, repository.ErrTargetOwner):
		code = "owner"
	case errors.Is(err, repository.ErrNotFound):
		code = "missing"
	case errors.Is(err, repository.ErrTargetNotApproved):
		code = "draft"
	case errors.Is(err, repository.ErrTargetUnchanged):
		code = "unchanged"
	default:
		log.Println("❌ Targets error:", err)
	}
	targetBack(w, r, "err", code)
}

func (h *TargetsHandler) show(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	q := r.URL.Query()
	v := render.TargetsView{
		Notice:    targetNotices[q.Get("msg")],
		Error:     targetErrors[q.Get("err")],
		FormOwner: acct.User.ID,
	}
	progress, err := h.Targets.Progress(r.Context(), acct.Workspace.ID)
	if err != nil {
		log.Println("❌ Targets progress:", err)
		v.Unavailable = true
	} else {
		v.Rows = targetRows(progress)
	}
	if members, err := h.Targets.Owners(r.Context(), acct.Workspace.ID); err == nil {
		for _, m := range members {
			name := m.FullName
			if name == "" {
				name = m.Email
			}
			v.Owners = append(v.Owners, render.TargetOwnerOption{ID: m.UserID, Name: name})
		}
	}
	v.Today = h.Targets.Today(r.Context()).Format(time.DateOnly)
	h.Renderer.OK(w, "targets", &render.RenderData{
		Account:     accountFor(r),
		Title:       "Targets",
		Description: "Set a number, watch the real figure, decide what to do",
		Page:        "targets",
		Targets:     v,
	})
}

func (h *TargetsHandler) save(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	baseline, err1 := typedMoney(r, r.PostFormValue("baseline"))
	target, err2 := typedMoney(r, r.PostFormValue("target"))
	budget, err3 := typedMoney(r, r.PostFormValue("budget"))
	if cmp.Or(err1, err2, err3) != nil {
		targetBack(w, r, "err", "money")
		return
	}
	_, err := h.Targets.Save(r.Context(), acct.Workspace.ID, acct.User.ID, services.TargetForm{
		Measure: r.PostFormValue("measure"), Baseline: baseline, Target: target,
		Budget: budget, From: r.PostFormValue("from"), To: r.PostFormValue("to"), Owner: r.PostFormValue("owner"),
	})
	if err != nil {
		targetFail(w, r, err)
		return
	}
	targetBack(w, r, "msg", "saved")
}

func (h *TargetsHandler) approve(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	if err := h.Targets.Approve(r.Context(), acct.Workspace.ID, acct.User.ID, id); err != nil {
		targetFail(w, r, err)
		return
	}
	targetBack(w, r, "msg", "approved")
}

func (h *TargetsHandler) revise(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	target, err1 := typedMoney(r, r.PostFormValue("target"))
	budget, err2 := typedMoney(r, r.PostFormValue("budget"))
	if cmp.Or(err1, err2) != nil {
		targetBack(w, r, "err", "money")
		return
	}
	err := h.Targets.Revise(r.Context(), acct.Workspace.ID, acct.User.ID, id,
		target, budget, r.PostFormValue("reason"))
	if err != nil {
		targetFail(w, r, err)
		return
	}
	targetBack(w, r, "msg", "revised")
}

var targetStateLabels = map[string]string{
	"nodata":     "No data yet",
	"upcoming":   "Not started",
	"inprogress": "In progress",
	"reached":    "Target reached",
	"missed":     "Missed",
}

// plainCents writes cents as an amount for a form field: 1000.00.
func plainCents(c int64) string { return fmt.Sprintf("%d.%02d", c/100, c%100) }

func targetRows(in []domain.TargetProgress) []render.TargetRow {
	var out []render.TargetRow
	for _, p := range in {
		t := p.Target
		row := render.TargetRow{
			ID: t.ID, Measure: domain.TargetMeasureLabel(t.Measure),
			Period: t.PeriodStart.Format("Jan 2, 2006") + " – " + t.PeriodEnd.Format("Jan 2, 2006"),
			Owner:  t.OwnerName, Approved: t.Approved(), Revised: t.Revisions,
			Target: domain.Dollars(t.TargetCents), TargetInput: plainCents(t.TargetCents),
			Known: p.Actual.Known, State: p.State, StateLabel: targetStateLabels[p.State],
		}
		if t.BaselineCents != nil {
			row.Baseline, row.HasBaseline = domain.Dollars(*t.BaselineCents), true
		}
		if t.BudgetCents != nil {
			row.Budget, row.HasBudget = domain.Dollars(*t.BudgetCents), true
			row.BudgetInput = plainCents(*t.BudgetCents)
		}
		if p.Actual.Known {
			row.Actual = domain.Dollars(p.Actual.Cents)
			row.Percent = p.Percent
			row.Over = p.GapCents < 0
			if row.Over {
				row.Gap = domain.Dollars(-p.GapCents)
			} else {
				row.Gap = domain.Dollars(p.GapCents)
			}
			row.Bar = min(max(p.Percent, 0), 100)
		}
		if p.State == "inprogress" {
			row.HasPace, row.AheadOfPace = true, p.AheadOfPace
			row.Pace = domain.Dollars(p.PaceCents)
			if p.AheadOfPace {
				row.PaceGap = domain.Dollars(p.Actual.Cents - p.PaceCents)
			} else {
				row.PaceGap = domain.Dollars(p.PaceCents - p.Actual.Cents)
			}
		}
		out = append(out, row)
	}
	return out
}
