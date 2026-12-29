package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"aumkeeper/internal/advice"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// The owner's recommendations and brief (#1467). An owner's
// answer is recorded and changes nothing else.
const (
	AdvicePath = "/advice"
	BriefPath  = "/brief"
)

// AdviceSource reads the records behind both pages. It checks again, in the
// database, that the person owns the business.
type AdviceSource interface {
	Facts(ctx context.Context, ws, userID int, now time.Time) (*advice.Facts, error)
	Brief(ctx context.Context, ws, userID int, now time.Time, span advice.Span) (repository.Brief, error)
	Decisions(ctx context.Context, ws, userID int, now time.Time) ([]advice.Decision, error)
	Decide(ctx context.Context, ws, userID int, now time.Time, a repository.Answer) error
}

// AdviceHandler serves GET /advice and GET /brief to a business's owner.
type AdviceHandler struct {
	Renderer *render.Renderer
	Source   AdviceSource
	Now      func() time.Time
}

func NewAdviceHandler(r *render.Renderer, s AdviceSource) *AdviceHandler {
	return &AdviceHandler{Renderer: r, Source: s, Now: time.Now}
}

// adviceTimeout bounds one page's reads.
const adviceTimeout = 10 * time.Second

// adviceShown is how many items a group shows before folding the rest.
const adviceShown = 5

func (h *AdviceHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() || acct.Role != domain.RoleOwner {
		http.Error(w, "Only the business owner can see this page.", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), adviceTimeout)
	defer cancel()
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPost {
		h.decide(ctx, w, r, acct)
		return
	}
	if r.URL.Path == BriefPath {
		h.brief(ctx, w, r, acct)
		return
	}
	data := &render.RenderData{Title: "What to do next", Description: "Recommendations from your own records", Page: "advice", Account: accountBar(acct)}
	now := h.Now()
	f, err := h.Source.Facts(ctx, acct.Workspace.ID, acct.User.ID, now)
	var decided []advice.Decision
	if err == nil {
		decided, err = h.Source.Decisions(ctx, acct.Workspace.ID, acct.User.ID, now)
	}
	if err != nil {
		log.Println("❌ Advice:", err)
		data.Advice.Unavailable = true
		h.Renderer.RenderStatus(w, http.StatusServiceUnavailable, "advice", data)
		return
	}
	data.Advice = adviceView(f, advice.Open(advice.Recommend(f), decided, f.Today, f.Scale), !data.Account.PlanEnded)
	data.Advice.Decided = decidedRows(f, decided)
	done := r.URL.Query().Get("done")
	data.Advice.Notice = adviceNotices[done]
	if done == advice.Approved && len(decided) > 0 && decided[0].Status == advice.Approved {
		data.Advice.Notice += " " + advice.Result(decided[0].Kind, decided[0].Measure)
	}
	if r.URL.Query().Get("gone") != "" {
		data.Advice.Error = "That recommendation has changed or was already answered since the page was opened, so nothing was recorded. Here is the latest."
	}
	h.Renderer.OK(w, "advice", data)
}

var adviceNotices = map[string]string{
	advice.Approved:  "Recorded. Nothing was changed for you: make the change yourself.",
	advice.Rejected:  "Recorded. You won't be asked again for 4 weeks, unless it becomes more urgent or much larger.",
	advice.Postponed: "Recorded. It comes back in 7 days, or sooner if it becomes more urgent or much larger.",
}

// decide records an answer, POST /advice.
func (h *AdviceHandler) decide(ctx context.Context, w http.ResponseWriter, r *http.Request, acct domain.Account) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	ref, err := strconv.Atoi(r.PostFormValue("ref"))
	status := r.PostFormValue("answer")
	worth, err2 := strconv.ParseInt(r.PostFormValue("worth"), 10, 64)
	urgency, err3 := strconv.Atoi(r.PostFormValue("urgency"))
	size, err4 := strconv.ParseInt(r.PostFormValue("size"), 10, 64)
	if _, ok := advice.AskAgainDays[status]; !ok || err != nil || err2 != nil || err3 != nil || err4 != nil || worth < 0 || size < 0 {
		http.Error(w, "Choose an answer on the page.", http.StatusBadRequest)
		return
	}
	switch err := h.Source.Decide(ctx, acct.Workspace.ID, acct.User.ID, h.Now(), repository.Answer{
		Kind: r.PostFormValue("kind"), Period: r.PostFormValue("period"), Ref: ref, Status: status,
		Urgency: advice.Urgency(urgency), WorthCents: worth, Size: size}); {
	case errors.Is(err, repository.ErrAdviceGone):
		http.Redirect(w, r, AdvicePath+"?gone=1", http.StatusSeeOther)
	case err != nil:
		log.Println("❌ Advice decision:", err)
		http.Error(w, "Your answer couldn't be recorded. Nothing was changed. Please go back and try again.", http.StatusInternalServerError)
	default:
		http.Redirect(w, r, AdvicePath+"?done="+status, http.StatusSeeOther)
	}
}

func decidedRows(f *advice.Facts, ds []advice.Decision) []render.AdviceDecided {
	word := map[string]string{advice.Approved: "You approved this", advice.Rejected: "You turned this down", advice.Postponed: "You postponed this"}
	var out []render.AdviceDecided
	type question struct {
		kind, period string
		ref          int
	}
	seen := map[question]bool{}
	for _, d := range ds { // newest first
		q := question{d.Kind, d.Period, d.Ref}
		old := seen[q]
		seen[q] = true
		// An approval stays for its result. Any other answer counts only
		// while it is the newest and still holds.
		if d.Status != advice.Approved && (old || !f.Today.Before(d.AskAgain)) {
			continue
		}
		row := render.AdviceDecided{Title: d.Title, Answer: word[d.Status] + " on " + d.DecidedOn.Format("January 2"), Outcome: d.Outcome(f.Today, f.Money)}
		if d.Status != advice.Approved {
			row.Answer += ". It can come back on " + d.AskAgain.Format("January 2")
		}
		out = append(out, row)
	}
	return out
}

func adviceView(f *advice.Facts, items []advice.Item, canDecide bool) render.AdviceView {
	v := render.AdviceView{Count: len(items), CanDecide: canDecide, Period: dateRange(f.From, f.To), Gaps: advice.Gaps(f), Forecast: f.Forecast.Text(), NotCounted: f.NotCounted}
	when := map[advice.Urgency]string{advice.Now: "Do this now", advice.Soon: "This week", advice.Plan: "When you have time"}
	for _, g := range []struct{ key, title string }{
		{advice.GroupProfit, "Earn more on what you sell"},
		{advice.GroupBuying, "Buy the right amount"},
		{advice.GroupStock, "Stop losing stock"},
		{advice.GroupMoney, "Money owed and money out"},
	} {
		group := render.AdviceGroup{Key: g.key, Title: g.title}
		for _, it := range items {
			if it.Group != g.key {
				continue
			}
			row := render.AdviceRow{Item: it, When: when[it.Urgency], CanDecide: canDecide}
			if len(group.Items) < adviceShown {
				group.Items = append(group.Items, row)
			} else {
				group.More = append(group.More, row)
			}
		}
		if len(group.Items) > 0 {
			v.Groups = append(v.Groups, group)
		}
	}
	return v
}

func dateRange(from, to time.Time) string {
	if from.Equal(to) {
		return to.Format("Monday, January 2")
	}
	return from.Format("January 2") + " to " + to.Format("January 2, 2006")
}

func (h *AdviceHandler) brief(ctx context.Context, w http.ResponseWriter, r *http.Request, acct domain.Account) {
	span := advice.Span(r.URL.Query().Get("span"))
	if span != advice.Week && span != advice.Month {
		span = advice.Day
	}
	data := &render.RenderData{Title: "Your brief", Description: "What happened and what to do tomorrow", Page: "brief", Account: accountBar(acct)}
	v := &data.Brief
	for _, s := range []struct {
		span  advice.Span
		label string
	}{{advice.Day, "Today"}, {advice.Week, "Last 7 days"}, {advice.Month, "Last 4 weeks"}} {
		v.Spans = append(v.Spans, render.BriefSpan{Label: s.label, URL: BriefPath + "?span=" + string(s.span), Current: s.span == span})
	}
	now := h.Now()
	b, err := h.Source.Brief(ctx, acct.Workspace.ID, acct.User.ID, now, span)
	var f *advice.Facts
	var decided []advice.Decision
	if err == nil {
		f, err = h.Source.Facts(ctx, acct.Workspace.ID, acct.User.ID, now)
	}
	if err == nil {
		decided, err = h.Source.Decisions(ctx, acct.Workspace.ID, acct.User.ID, now)
	}
	if err != nil {
		log.Println("❌ Brief:", err)
		v.Unavailable = true
		h.Renderer.RenderStatus(w, http.StatusServiceUnavailable, "brief", data)
		return
	}
	items := advice.Open(advice.Recommend(f), decided, f.Today, f.Scale)
	v.Period, v.Changes, v.Advice = dateRange(b.From, b.To), b.Changes, len(items)
	v.Was = "before"
	switch span {
	case advice.Week:
		v.Versus = "the 7 days before"
	case advice.Month:
		v.Versus = "the 4 weeks before"
	default:
		v.Versus = "the same weekday in the last 4 weeks, up to this time of day"
		v.Was, v.Spread = "usually", "is outside everything those days did"
	}
	v.NoComparison = advice.NoComparison(b.Changes, span)
	for _, c := range b.Changes {
		switch c.State {
		case "better":
			v.Better = append(v.Better, c)
		case "worse":
			v.Worse = append(v.Worse, c)
		}
	}
	v.Steps = advice.NextSteps(b.Tomorrow, items, f.Money)
	v.TomorrowDate = b.Tomorrow.Date.Format("Monday, January 2")
	h.Renderer.OK(w, "brief", data)
}
