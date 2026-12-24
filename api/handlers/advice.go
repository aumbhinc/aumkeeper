package handlers

import (
	"context"
	"log"
	"net/http"
	"time"

	"aumkeeper/internal/advice"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// The owner's recommendations and brief (#1467). Both pages only read.
const (
	AdvicePath = "/advice"
	BriefPath  = "/brief"
)

// AdviceSource reads the records behind both pages. It checks again, in the
// database, that the person owns the business.
type AdviceSource interface {
	Facts(ctx context.Context, ws, userID int, now time.Time) (*advice.Facts, error)
	Brief(ctx context.Context, ws, userID int, now time.Time, span advice.Span) (repository.Brief, error)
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
	if r.URL.Path == BriefPath {
		h.brief(ctx, w, r, acct)
		return
	}
	data := &render.RenderData{Title: "What to do next", Description: "Recommendations from your own records", Page: "advice", Account: accountBar(acct)}
	f, err := h.Source.Facts(ctx, acct.Workspace.ID, acct.User.ID, h.Now())
	if err != nil {
		log.Println("❌ Advice:", err)
		data.Advice.Unavailable = true
		h.Renderer.RenderStatus(w, http.StatusServiceUnavailable, "advice", data)
		return
	}
	data.Advice = adviceView(f, advice.Recommend(f))
	h.Renderer.OK(w, "advice", data)
}

func adviceView(f *advice.Facts, items []advice.Item) render.AdviceView {
	v := render.AdviceView{Count: len(items), Period: dateRange(f.From, f.To), Gaps: advice.Gaps(f), Forecast: f.Forecast.Text()}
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
			row := render.AdviceRow{Item: it, When: when[it.Urgency]}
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
	if err == nil {
		f, err = h.Source.Facts(ctx, acct.Workspace.ID, acct.User.ID, now)
	}
	if err != nil {
		log.Println("❌ Brief:", err)
		v.Unavailable = true
		h.Renderer.RenderStatus(w, http.StatusServiceUnavailable, "brief", data)
		return
	}
	items := advice.Recommend(f)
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
