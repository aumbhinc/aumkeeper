package handlers

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// PerformanceHandler serves the staff performance pages. Owners and
// admins see everything. Other team members can rate teammates (a
// finished task, or their work in general) and see their own scorecard
// (the staff record with their email); the rest is 403 for them.
//
//	GET  /performance                          dashboard and leaderboard
//	                                           (others: rate your team)
//	GET  /performance/staff/{id}/rate          rate a teammate's work
//	POST /performance/staff/{id}/rate          save that rating
//	     ?period=day|week|month|all|custom&from=&to=&role=
//	GET  /performance/staff/{id}               a staff member's scorecard
//	GET  /performance/staff/{id}/photo         their profile photo
//	POST /performance/staff/{id}/photo         upload a profile photo
//	POST /performance/staff/{id}/feedback      add a manager comment
//	POST /performance/staff/{id}/plans         open an improvement plan
//	GET  /performance/tasks/{id}/review        rate a finished task
//	POST /performance/tasks/{id}/review        save the rating
//	POST /performance/plans/{id}/training      assign a training task
//	POST /performance/plans/{id}/resources     attach a video, photo or link
//	POST /performance/plans/{id}/close         close a plan
//	GET  /performance/resources/{id}/image     an attached training photo
type PerformanceHandler struct {
	Renderer *render.Renderer
	Service  *services.PerformanceService // nil when no database is configured
}

func NewPerformanceHandler(r *render.Renderer, svc *services.PerformanceService) *PerformanceHandler {
	return &PerformanceHandler{Renderer: r, Service: svc}
}

// Route patterns.
const (
	perfDashboard = "GET /performance"
	perfStaff     = "GET /performance/staff/{id}"
	perfPhoto     = "GET /performance/staff/{id}/photo"
	perfRate      = "GET /performance/staff/{id}/rate"
	perfStaffPost = "POST /performance/staff/{id}/{action}"
	perfReview    = "/performance/tasks/{id}/review"
	perfPlanPost  = "POST /performance/plans/{id}/{action}"
	perfResource  = "GET /performance/resources/{id}/image"
)

// Register adds the performance routes to mux, each wrapped by wrap (for
// example sign-in checks).
func (h *PerformanceHandler) Register(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	if wrap == nil {
		wrap = func(h http.Handler) http.Handler { return h }
	}
	for _, p := range []string{perfDashboard, perfStaff, perfPhoto, perfRate, perfStaffPost, perfReview, perfPlanPost, perfResource} {
		mux.Handle(p, wrap(h))
	}
}

var (
	perfNotices = map[string]string{
		"reviewed":    "Rating saved.",
		"rated":       "Thanks! Your rating was saved.",
		"feedback":    "Feedback added.",
		"plan":        "Improvement plan started. Add training tasks and materials below.",
		"training":    "Training task assigned.",
		"resource":    "Training material attached.",
		"plan_closed": "Improvement plan closed.",
		"photo":       "Photo updated.",
	}
	perfErrors = map[string]string{
		"photo-missing": "Choose a photo to upload.",
		"photo-large":   "Photos can be up to 5 MB. Choose a smaller one.",
		"photo-type":    "Choose a JPEG, PNG, GIF or WebP photo.",
		"plan_missing":  "That improvement plan no longer exists or is already closed.",
		"failed":        "Something went wrong. Please try again.",
	}
)

// rater is the signed-in user; without sign-in (local mode) they manage.
func rater(r *http.Request) services.Rater {
	acct, ok := AccountFrom(r.Context())
	return services.Rater{User: acct.User, Manager: !ok || acct.CanManageTeam()}
}

// memberAllowed reports whether a team member who isn't an owner or
// admin may use this route. Their own scorecard is checked later.
func memberAllowed(pattern, action string) bool {
	switch pattern {
	case perfDashboard, perfStaff, perfPhoto, perfResource, perfReview, perfRate:
		return true
	case perfStaffPost:
		return action == "rate"
	}
	return false
}

func (h *PerformanceHandler) forbidden(w http.ResponseWriter, r *http.Request) {
	h.render(w, r, http.StatusForbidden, "performance", "Staff performance", render.PerformanceView{Forbidden: true})
}

func (h *PerformanceHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	who := rater(r)
	if !who.Manager && !memberAllowed(r.Pattern, r.PathValue("action")) {
		h.forbidden(w, r)
		return
	}
	if h.Service == nil {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Retry-After", "30")
			http.Error(w, "Database is unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
			return
		}
		h.render(w, r, http.StatusOK, "performance", "Staff performance", render.PerformanceView{Unavailable: true, Period: "month"})
		return
	}

	id, _ := strconv.Atoi(r.PathValue("id"))
	switch pattern := r.Pattern; {
	case (pattern == perfDashboard || (pattern == "" && r.URL.Path == "/performance")) && !who.Manager:
		h.team(w, r)
	case pattern == perfDashboard || (pattern == "" && r.URL.Path == "/performance"):
		h.dashboard(w, r)
	case pattern == perfStaff:
		h.scorecard(w, r, id, http.StatusOK, nil, nil)
	case pattern == perfRate:
		h.showRate(w, r, id, http.StatusOK, nil, nil)
	case pattern == perfPhoto:
		h.servePhoto(w, r, id)
	case pattern == perfResource:
		h.serveResource(w, r, id)
	case pattern == perfReview && r.Method == http.MethodGet:
		h.reviewForm(w, r, id)
	case pattern == perfReview && r.Method == http.MethodPost:
		h.saveReview(w, r, id)
	case pattern == perfStaffPost:
		h.staffAction(w, r, id, r.PathValue("action"))
	case pattern == perfPlanPost:
		h.planAction(w, r, id, r.PathValue("action"))
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *PerformanceHandler) render(w http.ResponseWriter, r *http.Request, status int, page, title string, view render.PerformanceView) {
	h.Renderer.RenderStatus(w, status, page, &render.RenderData{
		Title: title, Description: "Staff performance, ratings and training", Page: page,
		Account: accountFor(r), Auth: render.AuthView{UserEmail: accountFor(r).Email},
		Performance: view,
	})
}

func (h *PerformanceHandler) fail(w http.ResponseWriter, what string, err error) {
	log.Printf("❌ %s error: %v", what, err)
	http.Error(w, "Something went wrong. Please try again.", http.StatusInternalServerError)
}

// ---------------------------------------------------------------------------
// Filters

// filters reads the period and position filters into the view. When
// allTime is set, a missing period means all time instead of this month.
func (h *PerformanceHandler) filters(r *http.Request, view *render.PerformanceView, base string, allTime bool) services.Period {
	q := r.URL.Query()
	key := q.Get("period")
	if key == "" && allTime {
		key = "all"
	}
	p, err := h.Service.ResolvePeriod(r.Context(), key, q.Get("from"), q.Get("to"))
	var fe services.FieldErrors
	if errors.As(err, &fe) {
		view.FilterErrors = fe
		view.From, view.To = q.Get("from"), q.Get("to")
		fallback := "month"
		if allTime {
			fallback = "all"
		}
		p, _ = h.Service.ResolvePeriod(r.Context(), fallback, "", "")
	}
	view.Period, view.PeriodLabel = p.Key, p.Label
	if p.Key == "custom" {
		view.From, view.To = p.From.Format("2006-01-02"), p.To.Format("2006-01-02")
	}
	view.Role = q.Get("role")

	keep := url.Values{}
	if view.Role != "" {
		keep.Set("role", view.Role)
	}
	for _, opt := range []struct{ key, label string }{
		{"day", "Today"}, {"week", "This week"}, {"month", "This month"}, {"all", "All time"},
	} {
		v := url.Values{}
		for k, vs := range keep {
			v[k] = vs
		}
		v.Set("period", opt.key)
		view.Periods = append(view.Periods, render.ReportPreset{
			Label: opt.label, URL: base + "?" + v.Encode(), Active: p.Key == opt.key,
		})
	}
	cur := url.Values{"period": {p.Key}}
	if p.Key == "custom" {
		cur.Set("from", view.From)
		cur.Set("to", view.To)
	}
	view.Query = cur.Encode()
	return p
}

// ---------------------------------------------------------------------------
// Dashboard

func (h *PerformanceHandler) dashboard(w http.ResponseWriter, r *http.Request) {
	view := render.PerformanceView{Notice: perfNotices[r.URL.Query().Get("msg")]}
	p := h.filters(r, &view, "/performance", false)

	d, err := h.Service.Dashboard(r.Context(), workspaceID(r), p, view.Role)
	if err != nil {
		log.Println("❌ performance dashboard error:", err)
		view.Unavailable = true
		h.render(w, r, http.StatusOK, "performance", "Staff performance", view)
		return
	}
	view.Role, view.Roles = d.Role, d.Roles
	view.AwaitingReview = d.AwaitingReview

	completion := "—"
	if pct := d.Totals.CompletionPercent(); pct >= 0 {
		completion = fmt.Sprintf("%d%% complete", pct)
	}
	avg, avgSub := "—", "No reviews yet"
	if d.Reviews > 0 {
		avg = fmt.Sprintf("%.1f", d.Average)
		avgSub = render.Stars(d.Average) + " · " + plural(d.Reviews, "review")
	}
	view.KPIs = []render.PerfKPI{
		{Label: "Active staff", Value: strconv.Itoa(d.ActiveStaff), Sub: positionSub(d.Role)},
		{Label: "Tasks assigned", Value: strconv.Itoa(d.Totals.Assigned), Sub: cancelledSub(d.Totals.Cancelled)},
		{Label: "Completed", Value: strconv.Itoa(d.Totals.Completed), Sub: completion, Tone: "good"},
		{Label: "Overdue", Value: strconv.Itoa(d.Totals.Overdue), Sub: plural(d.Totals.Pending, "other open task"), Tone: toneIf(d.Totals.Overdue > 0, "bad")},
		{Label: "Average rating", Value: avg, Sub: avgSub, Tone: ratingTone(d.Average, d.Reviews)},
		{Label: "Need support", Value: strconv.Itoa(len(d.NeedsImprovement)), Sub: plural(d.AwaitingReview, "task") + " awaiting review", Tone: toneIf(len(d.NeedsImprovement) > 0, "warn")},
	}

	for _, sp := range d.Leaderboard {
		row := personRow(sp, view.Query)
		view.Leaderboard = append(view.Leaderboard, row)
		if row.Rated {
			view.Comparison = append(view.Comparison, row)
		}
	}
	for _, sp := range d.Top {
		view.Top = append(view.Top, personRow(sp, view.Query))
	}
	for _, sp := range d.NeedsImprovement {
		view.Needs = append(view.Needs, personRow(sp, view.Query))
	}
	for _, sp := range d.Improvers {
		view.Improvers = append(view.Improvers, personRow(sp, view.Query))
	}
	for _, sp := range d.Decliners {
		view.Decliners = append(view.Decliners, personRow(sp, view.Query))
	}
	view.WeeklyRating = ratingBars(d.Weekly, "week")
	view.MonthlyRating = ratingBars(d.Monthly, "month")
	view.WeeklyTasks = taskBars(d.Weekly, "week")
	view.MonthlyTasks = taskBars(d.Monthly, "month")

	h.render(w, r, http.StatusOK, "performance", "Staff performance", view)
}

func positionSub(role string) string {
	if role == "" {
		return "All positions"
	}
	return role
}

func cancelledSub(n int) string {
	if n == 0 {
		return "Not counting cancelled tasks"
	}
	return plural(n, "cancelled task") + " not counted"
}

func toneIf(cond bool, tone string) string {
	if cond {
		return tone
	}
	return ""
}

func ratingTone(v float64, n int) string {
	switch {
	case n == 0:
		return ""
	case v < domain.LowRating:
		return "bad"
	case v >= domain.TopRating:
		return "good"
	}
	return ""
}

func photoURL(id int, at *time.Time) string {
	if at == nil {
		return ""
	}
	return fmt.Sprintf("/performance/staff/%d/photo?v=%d", id, at.UnixMilli())
}

// personRow turns a staff member's numbers into a list row.
func personRow(sp services.StaffPerformance, query string) render.PerfPerson {
	p := render.PerfPerson{
		ID: sp.Staff.ID, Name: sp.Name, Initials: initials(sp.Name), Role: sp.Staff.Role,
		PhotoURL: photoURL(sp.Staff.ID, sp.PhotoAt),
		Inactive: sp.Staff.Status != "" && sp.Staff.Status != "active",
		Href:     fmt.Sprintf("/performance/staff/%d", sp.Staff.ID),
		Rank:     sp.Rank, Rated: sp.Rated(), Reviews: sp.Ratings.Reviews,
		Assigned: sp.Tasks.Assigned, Completed: sp.Tasks.Completed, Pending: sp.Tasks.Pending,
		Overdue: sp.Tasks.Overdue, Cancelled: sp.Tasks.Cancelled,
		Completion: "—", Reasons: sp.Reasons, OpenPlans: sp.OpenPlans,
	}
	if query != "" {
		p.Href += "?" + query
	}
	if p.Rated {
		p.Rating = fmt.Sprintf("%.1f", sp.Ratings.Overall)
		p.RatingPct = perfPct(sp.Ratings.Overall, 5)
	}
	if c := sp.Tasks.CompletionPercent(); c >= 0 {
		p.Completion = fmt.Sprintf("%d%%", c)
		p.CompletionPct = c
	}
	if sp.Tasks.WithDue > 0 {
		p.OnTime = fmt.Sprintf("%d of %d on time", sp.Tasks.OnTime, sp.Tasks.WithDue)
	}
	if c, ok := sp.Change(); ok {
		switch {
		case c >= 0.05:
			p.Change, p.Up = fmt.Sprintf("▲ %.1f", c), true
		case c <= -0.05:
			p.Change, p.Down = fmt.Sprintf("▼ %.1f", -c), true
		default:
			p.Change = "No change"
		}
	}
	return p
}

// perfPct is v as a percentage of of, clamped to 0-100.
func perfPct(v, of float64) int {
	if of <= 0 || v <= 0 {
		return 0
	}
	return max(0, min(100, int(math.Round(v*100/of))))
}

func bucketLabel(t time.Time, unit string) string {
	if unit == "month" {
		return t.Format("Jan")
	}
	return t.Format("Jan 2")
}

func ratingBars(points []domain.TrendPoint, unit string) []render.PerfBar {
	var out []render.PerfBar
	for _, p := range points {
		b := render.PerfBar{Label: bucketLabel(p.Start, unit), Value: "—", Empty: p.Reviews == 0}
		prefix := "Week of "
		if unit == "month" {
			prefix = ""
		}
		if p.Reviews > 0 {
			b.Value = fmt.Sprintf("%.1f", p.Average)
			b.Pct = perfPct(p.Average, 5)
			b.Low = p.Average < domain.LowRating
			b.Title = fmt.Sprintf("%s%s: %.1f from %s", prefix, bucketTitle(p.Start, unit), p.Average, plural(p.Reviews, "review"))
		} else {
			b.Title = prefix + bucketTitle(p.Start, unit) + ": no reviews"
		}
		out = append(out, b)
	}
	return out
}

func bucketTitle(t time.Time, unit string) string {
	if unit == "month" {
		return t.Format("January 2006")
	}
	return t.Format("Jan 2, 2006")
}

func taskBars(points []domain.TrendPoint, unit string) []render.PerfBar {
	most := 0
	for _, p := range points {
		most = max(most, p.Assigned)
	}
	var out []render.PerfBar
	for _, p := range points {
		b := render.PerfBar{
			Label: bucketLabel(p.Start, unit), Empty: p.Assigned == 0,
			Value: fmt.Sprintf("%d/%d", p.Completed, p.Assigned),
			Pct:   perfPct(float64(p.Assigned), float64(most)), Pct2: perfPct(float64(p.Completed), float64(most)),
		}
		prefix := "Week of "
		if unit == "month" {
			prefix = ""
		}
		b.Title = fmt.Sprintf("%s%s: %d of %d done", prefix, bucketTitle(p.Start, unit), p.Completed, p.Assigned)
		out = append(out, b)
	}
	return out
}

// ---------------------------------------------------------------------------
// Scorecard

// scorecard renders a staff member's profile. errs and form keep the
// values of a form that failed.
func (h *PerformanceHandler) scorecard(w http.ResponseWriter, r *http.Request, staffID, status int, errs map[string]string, form url.Values) {
	view := render.PerformanceView{
		Notice: perfNotices[r.URL.Query().Get("msg")],
		Error:  perfErrors[r.URL.Query().Get("err")],
	}
	base := fmt.Sprintf("/performance/staff/%d", staffID)
	who := rater(r)
	isMe, err := h.Service.IsMe(r.Context(), workspaceID(r), who.User, staffID)
	if err != nil {
		h.fail(w, "performance scorecard", err)
		return
	}
	if !who.Manager && !isMe {
		h.forbidden(w, r)
		return
	}
	p := h.filters(r, &view, base, true)

	sc, err := h.Service.Scorecard(r.Context(), workspaceID(r), staffID, p)
	if errors.Is(err, services.ErrStaffNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ performance scorecard error:", err)
		view.Unavailable = true
		h.render(w, r, http.StatusOK, "performance_staff", "Staff scorecard", view)
		return
	}

	card := &render.PerfScorecard{
		Person:     personRow(sc.StaffPerformance, ""),
		ReviewsMax: 50,
		Errors:     errs,
		Next:       base,
		Self:       !who.Manager,
		CanRate:    !isMe,
	}
	if card.Errors == nil {
		card.Errors = map[string]string{}
	}
	if form != nil {
		card.FeedbackText = form.Get("feedback")
		card.PlanNotes = form.Get("notes")
	}

	c := sc.Tasks
	completion := "—"
	if v := c.CompletionPercent(); v >= 0 {
		completion = fmt.Sprintf("%d%%", v)
	}
	rating, ratingSub := "—", "No reviews in this period"
	if sc.Rated() {
		rating = fmt.Sprintf("%.1f", sc.Ratings.Overall)
		ratingSub = render.Stars(sc.Ratings.Overall) + " · " + plural(sc.Ratings.Reviews, "review")
	}
	card.KPIs = []render.PerfKPI{
		{Label: "Tasks assigned", Value: strconv.Itoa(c.Assigned), Sub: cancelledSub(c.Cancelled)},
		{Label: "Completed", Value: strconv.Itoa(c.Completed), Tone: "good", Sub: card.Person.OnTime},
		{Label: "Pending", Value: strconv.Itoa(c.Pending), Sub: "Open, not yet due"},
		{Label: "Overdue", Value: strconv.Itoa(c.Overdue), Tone: toneIf(c.Overdue > 0, "bad"), Sub: "Open, past due date"},
		{Label: "Completion", Value: completion, Sub: "Completed ÷ assigned"},
		{Label: "Average rating", Value: rating, Sub: ratingSub, Tone: ratingTone(sc.Ratings.Overall, sc.Ratings.Reviews)},
	}

	values := map[string]float64{
		domain.CategoryCompletion:  sc.Ratings.Completion,
		domain.CategoryQuality:     sc.Ratings.Quality,
		domain.CategoryTimeliness:  sc.Ratings.Timeliness,
		domain.CategoryConsistency: sc.Ratings.Consistency,
		domain.CategoryTraining:    sc.Ratings.Training,
	}
	for _, cat := range domain.RatingCategories {
		pc := render.PerfCategory{Key: cat.Key, Label: cat.Label, Question: cat.Question, Count: sc.Ratings.Reviews}
		if cat.Key == domain.CategoryTraining {
			pc.Count = sc.Ratings.TrainingReviews
		}
		if pc.Count > 0 {
			v := values[cat.Key]
			pc.Rated, pc.Value, pc.Pct, pc.Low = true, fmt.Sprintf("%.1f", v), perfPct(v, 5), v < domain.LowRating
		}
		card.Categories = append(card.Categories, pc)
	}

	card.WeeklyRating = ratingBars(sc.Weekly, "week")
	card.MonthlyRating = ratingBars(sc.Monthly, "month")
	card.WeeklyTasks = taskBars(sc.Weekly, "week")

	loc := h.Service.Location(r.Context())
	today := h.Service.Today(r.Context())
	for _, rv := range sc.Reviews {
		row := render.PerfReviewRow{
			TaskID: rv.TaskID, Title: rv.TaskTitle, Training: rv.TaskKind == domain.TaskKindTraining,
			Reviewer: reviewerLabel(rv, card.Self), Comment: rv.Comment,
			Overall: fmt.Sprintf("%.1f", rv.Overall), OverallPct: perfPct(rv.Overall, 5),
			Low: rv.Overall < domain.LowRating, Position: rv.JobRole, Name: rv.StaffName,
			Teammate: rv.Kind == domain.ReviewKindTeammate,
		}
		mine := rv.ReviewerID == who.User.ID
		switch {
		case row.Teammate:
			row.Title = "Overall work"
			if mine && rv.RatedOn != nil && rv.RatedOn.Format("2006-01-02") == today.Format("2006-01-02") {
				row.EditURL = fmt.Sprintf("/performance/staff/%d/rate?next=%s", rv.StaffID, url.QueryEscape(base))
			}
		case mine && rv.TaskID > 0:
			row.EditURL = fmt.Sprintf("/performance/tasks/%d/review?next=%s", rv.TaskID, url.QueryEscape(base))
		}
		row.CanEdit = row.EditURL != ""
		when := rv.ReviewedAt
		if rv.CompletedAt != nil {
			when = *rv.CompletedAt
		}
		row.Date = when.In(loc).Format("Jan 2, 2006")
		if rv.OnTime != nil {
			row.OnTime = map[bool]string{true: "On time", false: "Late"}[*rv.OnTime]
		}
		ratings := rv.Ratings()
		for _, cat := range domain.RatingCategories {
			row.Scores = append(row.Scores, render.PerfScore{Label: cat.Label, Value: ratings[cat.Key]})
		}
		card.Reviews = append(card.Reviews, row)
	}
	if card.Self {
		sc.Awaiting = nil
	}
	for _, t := range sc.Awaiting {
		a := render.PerfAwaiting{ID: t.ID, Title: t.Title, Training: t.Kind == domain.TaskKindTraining}
		if t.CompletedAt != nil {
			a.Done = "Done " + t.CompletedAt.In(loc).Format("Jan 2")
		}
		card.Awaiting = append(card.Awaiting, a)
	}
	for _, f := range sc.Feedback {
		card.Feedback = append(card.Feedback, render.PerfFeedbackRow{
			Author: f.AuthorName, When: f.CreatedAt.In(loc).Format("Jan 2, 2006"), Body: f.Body,
		})
	}
	now := time.Now()
	for _, pl := range sc.Plans {
		card.Plans = append(card.Plans, planRow(pl, loc, now))
		if pl.Status == domain.PlanOpen {
			card.HasOpenPlan = true
		}
	}
	if !card.Self && len(sc.Reviews) > 0 && sc.Reviews[0].Overall < domain.LowRating && !card.HasOpenPlan {
		card.PlanSuggested = true
	}

	view.Card = card
	h.render(w, r, status, "performance_staff", sc.Name+" · Scorecard", view)
}

// reviewerLabel names who gave a rating. On people's own scorecards,
// teammates' ratings are anonymous; managers are named.
func reviewerLabel(rv domain.TaskReview, self bool) string {
	switch {
	case self && !rv.ByManager:
		return "A teammate"
	case !rv.ByManager:
		return rv.ReviewerName + " (teammate)"
	}
	return rv.ReviewerName
}

func planRow(pl domain.ImprovementPlan, loc *time.Location, now time.Time) render.PerfPlanRow {
	row := render.PerfPlanRow{
		ID: pl.ID, Open: pl.Status == domain.PlanOpen, Notes: pl.Notes, Outcome: pl.Outcome,
		Opened: pl.CreatedAt.In(loc).Format("Jan 2, 2006"), By: pl.CreatedByName,
		BaselineReviews: pl.BaselineReviews, AfterReviews: pl.AfterReviews,
	}
	if pl.ClosedAt != nil {
		row.Closed = pl.ClosedAt.In(loc).Format("Jan 2, 2006")
	}
	if pl.Baseline != nil {
		row.Baseline = fmt.Sprintf("%.1f", *pl.Baseline)
	}
	if pl.After != nil && pl.AfterReviews > 0 {
		row.After = fmt.Sprintf("%.1f", *pl.After)
		if pl.Baseline != nil {
			switch d := *pl.After - *pl.Baseline; {
			case d >= 0.05:
				row.Result, row.Up = fmt.Sprintf("▲ %.1f since the plan started", d), true
			case d <= -0.05:
				row.Result, row.Down = fmt.Sprintf("▼ %.1f since the plan started", -d), true
			default:
				row.Result = "No change since the plan started"
			}
		}
	}
	row.TrainingDone, row.TrainingTotal = pl.TrainingDone()
	row.TrainingPct = perfPct(float64(row.TrainingDone), float64(row.TrainingTotal))
	row.Training = TaskRows(pl.Training, now, loc)
	for _, res := range pl.Resources {
		rr := render.PerfResourceRow{ID: res.ID, Kind: res.Kind, Title: res.Title, URL: res.URL}
		if res.HasImage {
			rr.ImageURL = fmt.Sprintf("/performance/resources/%d/image", res.ID)
		}
		row.Resources = append(row.Resources, rr)
	}
	return row
}

// ---------------------------------------------------------------------------
// Staff actions: photo, feedback, improvement plan

func (h *PerformanceHandler) staffAction(w http.ResponseWriter, r *http.Request, staffID int, action string) {
	ctx := r.Context()
	acct, _ := AccountFrom(ctx)
	back := func(msg string) string {
		return fmt.Sprintf("/performance/staff/%d?msg=%s", staffID, msg)
	}
	var err error
	switch action {
	case "rate":
		h.saveRate(w, r, staffID)
		return
	case "photo":
		// Photos can also be added from the staff edit page; only that
		// exact page is accepted as a return address.
		editPage := fmt.Sprintf("/staffs/%d/edit", staffID)
		photoBack := func(perf, edit string) string {
			if r.URL.Query().Get("next") == editPage {
				return editPage + "?" + edit
			}
			return fmt.Sprintf("/performance/staff/%d?%s", staffID, perf)
		}
		data, reason := readUploadedImage(w, r)
		if reason != "" {
			q := "err=photo-" + strings.TrimPrefix(reason, "image-")
			http.Redirect(w, r, photoBack(q, q), http.StatusSeeOther)
			return
		}
		err = h.Service.SetPhoto(ctx, workspaceID(r), staffID, data)
		var ie *services.ImageError
		if errors.As(err, &ie) {
			http.Redirect(w, r, photoBack("err=photo-type", "err=photo-type"), http.StatusSeeOther)
			return
		}
		if err == nil {
			http.Redirect(w, r, photoBack("msg=photo", "photo=1"), http.StatusSeeOther)
			return
		}
	case "feedback":
		_, err = h.Service.AddFeedback(ctx, workspaceID(r), acct.User, staffID, r.PostFormValue("feedback"))
		if err == nil {
			http.Redirect(w, r, back("feedback")+"#feedback", http.StatusSeeOther)
			return
		}
	case "plans":
		_, err = h.Service.CreatePlan(ctx, workspaceID(r), acct.User, staffID, r.PostFormValue("notes"))
		if err == nil {
			http.Redirect(w, r, back("plan")+"#plans", http.StatusSeeOther)
			return
		}
	default:
		http.NotFound(w, r)
		return
	}

	var fe services.FieldErrors
	switch {
	case errors.As(err, &fe):
		h.scorecard(w, r, staffID, http.StatusUnprocessableEntity, fe, r.PostForm)
	case errors.Is(err, services.ErrStaffNotFound):
		http.NotFound(w, r)
	default:
		h.fail(w, "performance "+action, err)
	}
}

// ---------------------------------------------------------------------------
// Plan actions: training tasks, materials, closing

func (h *PerformanceHandler) planAction(w http.ResponseWriter, r *http.Request, planID int, action string) {
	ctx := r.Context()
	acct, _ := AccountFrom(ctx)

	plan, err := h.Service.Plan(ctx, workspaceID(r), planID)
	if errors.Is(err, services.ErrPlanNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.fail(w, "performance plan", err)
		return
	}
	back := func(msg string) string {
		return fmt.Sprintf("/performance/staff/%d?msg=%s#plan-%d", plan.StaffID, msg, plan.ID)
	}

	switch action {
	case "training":
		var due *time.Time
		if s := strings.TrimSpace(r.PostFormValue("dueDate")); s != "" {
			d, perr := time.Parse("2006-01-02", s)
			if perr != nil || d.Year() < 2000 || d.Year() > 2100 {
				h.scorecard(w, r, plan.StaffID, http.StatusUnprocessableEntity,
					map[string]string{"training_dueDate": "Enter a date like 2026-12-31.", "plan": strconv.Itoa(plan.ID)}, r.PostForm)
				return
			}
			due = &d
		}
		_, err = h.Service.AddTraining(ctx, workspaceID(r), acct.User, planID, r.PostFormValue("title"), r.PostFormValue("notes"), due)
		if err == nil {
			http.Redirect(w, r, back("training"), http.StatusSeeOther)
			return
		}
	case "resources":
		kind, title, link, photo, reason := readResourceForm(w, r)
		if reason != "" {
			h.scorecard(w, r, plan.StaffID, http.StatusUnprocessableEntity,
				map[string]string{"resource_file": perfErrors["photo-"+strings.TrimPrefix(reason, "image-")], "plan": strconv.Itoa(plan.ID)}, nil)
			return
		}
		_, err = h.Service.AddResource(ctx, workspaceID(r), planID, kind, title, link, photo)
		if err == nil {
			http.Redirect(w, r, back("resource"), http.StatusSeeOther)
			return
		}
	case "close":
		_, err = h.Service.ClosePlan(ctx, workspaceID(r), planID, r.PostFormValue("outcome"))
		if err == nil {
			http.Redirect(w, r, back("plan_closed"), http.StatusSeeOther)
			return
		}
	default:
		http.NotFound(w, r)
		return
	}

	var fe services.FieldErrors
	switch {
	case errors.As(err, &fe):
		fe["plan"] = strconv.Itoa(plan.ID)
		h.scorecard(w, r, plan.StaffID, http.StatusUnprocessableEntity, fe, r.PostForm)
	case errors.Is(err, services.ErrPlanNotFound):
		http.Redirect(w, r, fmt.Sprintf("/performance/staff/%d?err=plan_missing", plan.StaffID), http.StatusSeeOther)
	default:
		h.fail(w, "performance plan "+action, err)
	}
}

// readResourceForm reads the training material form, which may carry a
// photo. reason is set (as for readUploadedImage) when an attached file
// is too large or unreadable.
func readResourceForm(w http.ResponseWriter, r *http.Request) (kind, title, link string, photo []byte, reason string) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBody)
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				return "", "", "", nil, "image-large"
			}
			return "", "", "", nil, "image-missing"
		}
		defer r.MultipartForm.RemoveAll()
		if file, _, err := r.FormFile("image"); err == nil {
			defer file.Close()
			data, err := io.ReadAll(io.LimitReader(file, services.MaxProductImageBytes+1))
			if err != nil {
				return "", "", "", nil, "image-missing"
			}
			if len(data) > services.MaxProductImageBytes {
				return "", "", "", nil, "image-large"
			}
			photo = data
		}
	} else if err := r.ParseForm(); err != nil {
		return "", "", "", nil, "image-missing"
	}
	return r.PostFormValue("kind"), r.PostFormValue("title"), r.PostFormValue("url"), photo, ""
}

// ---------------------------------------------------------------------------
// Review form

func (h *PerformanceHandler) reviewForm(w http.ResponseWriter, r *http.Request, taskID int) {
	h.showReview(w, r, taskID, http.StatusOK, nil, nil, r.URL.Query().Get("next"))
}

// showReview renders the rating form. input and errs keep a failed
// submission's values.
func (h *PerformanceHandler) showReview(w http.ResponseWriter, r *http.Request, taskID, status int, input *services.ReviewInput, errs map[string]string, next string) {
	who := rater(r)
	t, existing, err := h.Service.ReviewTarget(r.Context(), workspaceID(r), taskID, who.User)
	if errors.Is(err, services.ErrTaskNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil && !errors.Is(err, services.ErrNotReviewable) && !errors.Is(err, services.ErrSelfReview) {
		h.fail(w, "review form", err)
		return
	}
	loc := h.Service.Location(r.Context())
	form := &render.PerfReviewForm{
		TaskID: t.ID, TaskTitle: t.Title, TaskNotes: t.Notes, Training: t.Kind == domain.TaskKindTraining,
		StaffID: t.StaffID, StaffName: t.StaffName, Errors: errs,
		Action: fmt.Sprintf("/performance/tasks/%d/review", t.ID),
	}
	if form.Errors == nil {
		form.Errors = map[string]string{}
	}
	form.Next = safeNext(next, "")
	if form.Next == "" && t.StaffID > 0 && who.Manager {
		form.Next = fmt.Sprintf("/performance/staff/%d", t.StaffID)
	}
	if form.Next == "" {
		form.Next = "/performance"
	}
	switch {
	case errors.Is(err, services.ErrSelfReview):
		form.Blocked = "This is your own task. Your teammates and managers rate it, and you'll see the result on your scorecard."
	case errors.Is(err, services.ErrNotReviewable) && t.StaffID == 0:
		form.Blocked = "Only tasks assigned to someone can be rated. Assign this task first."
	case errors.Is(err, services.ErrNotReviewable):
		form.Blocked = "Tasks can be rated once they are marked done."
	}
	if t.CompletedAt != nil {
		form.Completed = t.CompletedAt.In(loc).Format("Jan 2, 2006")
		if t.DueDate != nil {
			done := t.CompletedAt.In(loc)
			doneDay := time.Date(done.Year(), done.Month(), done.Day(), 0, 0, 0, 0, time.UTC)
			form.OnTime = map[bool]string{true: "Finished on time", false: "Finished late"}[!doneDay.After(*t.DueDate)]
		}
	}
	if t.DueDate != nil {
		form.Due = t.DueDate.Format("Jan 2, 2006")
	}

	if existing != nil {
		form.Role = existing.JobRole
	}
	fillRatingForm(form, existing, input, false)
	h.render(w, r, status, "performance_review", "Rate task", render.PerformanceView{Review: form})
}

// teammateQuestions word the categories for rating someone's work in
// general rather than one task.
var teammateQuestions = map[string]string{
	domain.CategoryCompletion:  "Gets the work they're given done",
	domain.CategoryQuality:     "Quality and accuracy of their work",
	domain.CategoryTimeliness:  "On time and reliable",
	domain.CategoryConsistency: "Keeps up the standard every day",
	domain.CategoryTraining:    "Learns and uses what they're trained on",
}

// fillRatingForm sets the categories and comment from the rater's earlier
// rating (existing) or a failed submission (input).
func fillRatingForm(form *render.PerfReviewForm, existing *domain.TaskReview, input *services.ReviewInput, teammate bool) {
	values := map[string]int{}
	if existing != nil {
		form.Existing = true
		values = existing.Ratings()
		form.Comment = existing.Comment
	}
	if input != nil {
		values, form.Comment = input.Ratings, input.Comment
	}
	for _, c := range domain.RatingCategories {
		q := c.Question
		if teammate && teammateQuestions[c.Key] != "" {
			q = teammateQuestions[c.Key]
		}
		form.Categories = append(form.Categories, render.PerfRatingInput{
			Key: c.Key, Label: c.Label, Question: q, Optional: c.Optional, Value: values[c.Key],
		})
	}
}

// readRatingForm reads the star ratings and comment from a rating form.
func readRatingForm(r *http.Request) services.ReviewInput {
	in := services.ReviewInput{Ratings: map[string]int{}, Comment: r.PostFormValue("comment")}
	for _, c := range domain.RatingCategories {
		v, err := strconv.Atoi(r.PostFormValue("rating_" + c.Key))
		if err != nil {
			v = 0
			if !c.Optional {
				v = -1 // missing: "Choose 1 to 5 stars."
			}
		}
		in.Ratings[c.Key] = v
	}
	return in
}

func clearMissing(in *services.ReviewInput) {
	for k, v := range in.Ratings {
		if v < 0 {
			in.Ratings[k] = 0
		}
	}
}

// showRate renders the form to rate a teammate's work in general.
func (h *PerformanceHandler) showRate(w http.ResponseWriter, r *http.Request, staffID, status int, input *services.ReviewInput, errs map[string]string) {
	who := rater(r)
	st, existing, err := h.Service.TeammateTarget(r.Context(), workspaceID(r), who.User, staffID)
	if errors.Is(err, services.ErrStaffNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil && !errors.Is(err, services.ErrNotReviewable) && !errors.Is(err, services.ErrSelfReview) {
		h.fail(w, "rate teammate form", err)
		return
	}
	name := strings.TrimSpace(strings.Join([]string{st.FirstName, st.LastName}, " "))
	form := &render.PerfReviewForm{
		Teammate: true, StaffID: st.ID, StaffName: name, TaskTitle: name, Role: st.Role,
		Action: fmt.Sprintf("/performance/staff/%d/rate", st.ID), Errors: errs,
		Next: safeNext(r.FormValue("next"), "/performance"),
	}
	if form.Errors == nil {
		form.Errors = map[string]string{}
	}
	switch {
	case errors.Is(err, services.ErrSelfReview):
		form.Blocked = "You can't rate yourself. Your teammates and managers do, and you'll see the result on your scorecard."
	case errors.Is(err, services.ErrNotReviewable):
		form.Blocked = name + " is no longer active, so they can't be rated."
	}
	fillRatingForm(form, existing, input, true)
	h.render(w, r, status, "performance_review", "Rate "+name, render.PerformanceView{Review: form})
}

func (h *PerformanceHandler) saveRate(w http.ResponseWriter, r *http.Request, staffID int) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	in := readRatingForm(r)
	_, err := h.Service.RateTeammate(r.Context(), workspaceID(r), rater(r), staffID, in)
	var fe services.FieldErrors
	switch {
	case errors.As(err, &fe):
		clearMissing(&in)
		h.showRate(w, r, staffID, http.StatusUnprocessableEntity, &in, fe)
		return
	case errors.Is(err, services.ErrStaffNotFound):
		http.NotFound(w, r)
		return
	case errors.Is(err, services.ErrSelfReview), errors.Is(err, services.ErrNotReviewable):
		clearMissing(&in)
		h.showRate(w, r, staffID, http.StatusUnprocessableEntity, &in, nil)
		return
	case err != nil:
		h.fail(w, "rate teammate", err)
		return
	}
	http.Redirect(w, r, withParam(safeNext(r.PostFormValue("next"), "/performance"), "msg", "rated", 0), http.StatusSeeOther)
}

// team is the page for team members who aren't owners or admins: rate
// teammates and open your own scorecard.
func (h *PerformanceHandler) team(w http.ResponseWriter, r *http.Request) {
	view := render.PerformanceView{Notice: perfNotices[r.URL.Query().Get("msg")]}
	tr, err := h.Service.TeamToRate(r.Context(), workspaceID(r), rater(r).User)
	if err != nil {
		log.Println("❌ performance team error:", err)
		view.Unavailable = true
		h.render(w, r, http.StatusOK, "performance", "Rate your team", view)
		return
	}
	loc := h.Service.Location(r.Context())
	team := &render.PerfTeam{Linked: len(tr.Mine) > 0, Days: services.RateableDays}
	person := func(st domain.Staff) render.PerfTeamPerson {
		name := strings.TrimSpace(strings.Join([]string{st.FirstName, st.LastName}, " "))
		return render.PerfTeamPerson{ID: st.ID, Name: name, Role: st.Role, Initials: initials(name)}
	}
	for _, st := range tr.Mine {
		team.Mine = append(team.Mine, person(st))
	}
	for _, st := range tr.Teammates {
		team.Teammates = append(team.Teammates, person(st))
	}
	for _, t := range tr.Tasks {
		row := render.PerfRateTask{ID: t.ID, Title: t.Title, Staff: t.StaffName, Training: t.Kind == domain.TaskKindTraining}
		if t.CompletedAt != nil {
			row.Done = "Done " + t.CompletedAt.In(loc).Format("Jan 2")
		}
		team.Tasks = append(team.Tasks, row)
	}
	view.Team = team
	h.render(w, r, http.StatusOK, "performance", "Rate your team", view)
}

func (h *PerformanceHandler) saveReview(w http.ResponseWriter, r *http.Request, taskID int) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}
	in := readRatingForm(r)
	next := r.PostFormValue("next")

	who := rater(r)
	rv, err := h.Service.SubmitReview(r.Context(), workspaceID(r), who, taskID, in)
	var fe services.FieldErrors
	switch {
	case errors.As(err, &fe):
		clearMissing(&in)
		h.showReview(w, r, taskID, http.StatusUnprocessableEntity, &in, fe, next)
		return
	case errors.Is(err, services.ErrTaskNotFound):
		http.NotFound(w, r)
		return
	case errors.Is(err, services.ErrNotReviewable), errors.Is(err, services.ErrSelfReview):
		clearMissing(&in)
		h.showReview(w, r, taskID, http.StatusUnprocessableEntity, &in, nil, next)
		return
	case err != nil:
		h.fail(w, "save review", err)
		return
	}
	fallback, msg := "/performance", "rated"
	if who.Manager {
		fallback, msg = fmt.Sprintf("/performance/staff/%d", rv.StaffID), "reviewed"
	}
	http.Redirect(w, r, withParam(safeNext(next, fallback), "msg", msg, 0), http.StatusSeeOther)
}

// ---------------------------------------------------------------------------
// Pictures

func (h *PerformanceHandler) servePhoto(w http.ResponseWriter, r *http.Request, staffID int) {
	data, at, err := h.Service.Photo(r.Context(), workspaceID(r), staffID)
	if errors.Is(err, services.ErrPhotoNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.fail(w, "staff photo", err)
		return
	}
	setPictureHeaders(w, r, "image/jpeg")
	http.ServeContent(w, r, "", at.Truncate(time.Second), bytes.NewReader(data))
}

func (h *PerformanceHandler) serveResource(w http.ResponseWriter, r *http.Request, id int) {
	data, at, err := h.Service.ResourceImage(r.Context(), workspaceID(r), id)
	if errors.Is(err, services.ErrResourceNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.fail(w, "training photo", err)
		return
	}
	setPictureHeaders(w, r, "image/jpeg")
	http.ServeContent(w, r, "", at.Truncate(time.Second), bytes.NewReader(data))
}
