package handlers

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/aumai"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/growth"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
	"aumkeeper/internal/success"
)

// AdminHandler is AumKeeper staff's overview of every business
// (BillingConfig's AdminEmails). Everyone else gets 404.
//
//	GET /admin                  sign-ups, trials, paying, follow-ups
//	GET /admin/businesses.csv   every business listed, for a spreadsheet
//	GET /admin/users            everyone, searchable (view only)
//	GET /admin/ai-economics     AI spending against plan revenue (#1093)
//	GET /admin/hq               the portfolio register, read-only (#1144)
//	GET /admin/success          customer success command center (#1192)
//	                            with Aum AI's Action Required inbox (#1201)
//	POST /admin/success/incidents/{id}/{acknowledge|close}
//	GET /admin/stores/live.json live stores' addresses and last change (#1198)
//
// Mount it behind RequireWorkspaceOrPlatformAdmin (the workspace may be nil).
type AdminHandler struct {
	Renderer *render.Renderer
	Admin    *services.AdminService
	Billing  *services.BillingService
	Loc      *time.Location
	Growth   func(context.Context) ([3]int64, error)
	// Journey reports conversion by entry path (#409). Optional.
	Journey func(context.Context) ([]growth.PathRow, error)
	// Funnel reports the visit-to-paying funnel (#939). Optional.
	Funnel func(context.Context) (growth.Funnel, error)
	// TaskTiming reports the Aum Direct benchmark task timing (#1224). Optional.
	TaskTiming func(context.Context) ([]growth.TaskRow, error)
	// GoOnline reports the zero-friction onboarding funnel (#1204). Optional.
	GoOnline func(context.Context) (repository.OnboardingFunnel, error)
	// PricedModel reports whether a model has its own price in AI_PRICES
	// rather than the fallback (#1093). Optional.
	PricedModel func(model string) bool
	// Success loads every business's lifecycle stage for the customer
	// success command center (#1192). Optional.
	Success func(context.Context) ([]success.Customer, bool, error)
	// SuccessWeeks summarizes activation by registration week (#1671).
	SuccessWeeks func(context.Context) ([]success.Week, error)
	// Incidents loads Aum AI's Action Required inbox (#1201). Optional.
	Incidents func(context.Context) (aumai.Inbox, error)
	// IncidentAct acknowledges or closes an incident (#1201). Optional.
	IncidentAct func(ctx context.Context, id int64, action string, userID int64) error
	// LiveStores lists published stores for the automatic store check
	// (#1198): address and last change only, no owner details. Optional.
	LiveStores func(context.Context) ([]repository.LiveStore, error)
}

func NewAdminHandler(r *render.Renderer, admin *services.AdminService, billing *services.BillingService, loc *time.Location) *AdminHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &AdminHandler{Renderer: r, Admin: admin, Billing: billing, Loc: loc}
}

func (h *AdminHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || h.Admin == nil || h.Billing == nil || !h.Billing.IsAdmin(acct.User.Email) {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/admin/success/incidents/") {
		h.incidentAct(w, r, acct)
		return
	}
	switch r.URL.Path {
	case "/admin":
		h.page(w, r, acct)
	case "/admin/businesses.csv":
		h.csv(w, r)
	case "/admin/growth":
		h.growth(w, r)
	case "/admin/users":
		h.users(w, r, acct)
	case "/admin/ai-economics":
		h.aiEconomics(w, r)
	case "/admin/hq":
		h.headquarters(w, r, acct)
	case "/admin/success":
		h.success(w, r)
	case "/admin/stores/live.json":
		h.liveStores(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (h *AdminHandler) page(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	data := &render.RenderData{Title: "Admin", Page: "admin", Account: accountBar(acct)}
	data.Auth.UserEmail = acct.User.Email
	o, err := h.Admin.Overview(r.Context())
	if err != nil {
		log.Println("❌ admin overview:", err)
		data.AdminOverview.Error = "The numbers can't be loaded right now. Try again in a minute."
	} else {
		data.AdminOverview = adminView(o, time.Now().In(h.Loc), h.Loc)
	}
	data.AdminOverview.Admins = h.Billing.AdminCount()
	h.Renderer.OK(w, "admin", data)
}

// adminView turns the overview into what the page shows.
func adminView(o domain.AdminOverview, now time.Time, loc *time.Location) render.AdminOverviewView {
	var v render.AdminOverviewView

	week := 0
	for i, d := range o.SignupsByDay {
		if i >= len(o.SignupsByDay)-7 {
			week += d.Count
		}
		v.ChartTotal += d.Count
		if d.Count > v.ChartMax {
			v.ChartMax = d.Count
		}
	}
	for i, d := range o.SignupsByDay {
		bar := render.AdminBar{Label: d.Day.Format("Mon Jan 2"), Count: d.Count, Today: i == len(o.SignupsByDay)-1}
		if v.ChartMax > 0 {
			bar.Pct = d.Count * 100 / v.ChartMax
		}
		v.Chart = append(v.Chart, bar)
	}

	paying := o.PayingCard + o.PayingInPerson
	v.Tiles = []render.AdminTile{
		{Label: "New businesses", Value: strconv.Itoa(week), Note: fmt.Sprintf("last 7 days · %d in %d days", v.ChartTotal, domain.FunnelDays)},
		{Label: "On a free trial", Value: strconv.Itoa(o.Trialing), Note: plural(o.TrialEnded, "trial") + " ended without paying · " + strconv.Itoa(o.Free) + " on Free"},
		{Label: "Paying", Value: strconv.Itoa(paying), Note: fmt.Sprintf("%d by card · %d in person · %s", o.PayingCard, o.PayingInPerson, plural(o.PaidLocations, "location"))},
		{Label: "Normalized MRR", Value: currency.PlatformFor("").Amount(int64(o.MonthlyCents)), Note: "from active plans"},
		{Label: "Open plan orders", Value: strconv.Itoa(o.OpenOrders), Note: "waiting for payment", Href: "/admin/billing", Alert: o.OpenOrders > 0},
		{Label: "New feedback", Value: strconv.Itoa(o.NewFeedback), Note: "not triaged yet", Href: "/admin/feedback?status=new", Alert: o.NewFeedback > 0},
	}
	if o.PastDue > 0 {
		v.Tiles = append(v.Tiles, render.AdminTile{Label: "Payment overdue", Value: strconv.Itoa(o.PastDue),
			Note: currency.PlatformFor("").Amount(int64(o.AtRiskCents)) + " MRR at risk", Href: "/admin/billing", Alert: true})
	}

	v.Retention, v.RetentionTotal = retentionRows(o.PaidCohorts)

	f := o.Funnel
	pct := func(n int) int {
		if f.Requested == 0 {
			return 0
		}
		return n * 100 / f.Requested
	}
	v.Funnel = []render.AdminFunnelStep{
		{Label: "Asked for a sign-in link", Count: f.Requested, Pct: pct(f.Requested), Note: "entered their email"},
		{Label: "Clicked the link", Count: f.Verified, Pct: pct(f.Verified), Note: fmt.Sprintf("%d%% of sign-ups", pct(f.Verified))},
		{Label: "Set up a business", Count: f.SetUp, Pct: pct(f.SetUp), Note: fmt.Sprintf("%d%% of sign-ups", pct(f.SetUp))},
	}

	v.ActivationSteps = domain.ActivationLabels[:]
	var total domain.ActivationCohort
	for i := len(o.Activation) - 1; i >= 0; i-- { // newest first
		c := o.Activation[i]
		v.Activation = append(v.Activation, cohortRow(c.WeekStart.Format("Jan 2"), c))
		total.SignedUp += c.SignedUp
		for s := range c.Reached {
			total.Reached[s] += c.Reached[s]
		}
	}
	v.ActivationTotal = cohortRow("All weeks", total)

	counts := map[string]int{}
	type ending struct {
		at  time.Time
		row render.AdminBusinessRow
	}
	var soon []ending
	for _, b := range o.Recent {
		row := adminBusinessRow(b, now, loc)
		counts[row.Stage]++
		v.Businesses = append(v.Businesses, row)
		if row.Stage == "trial" && b.Sub.TrialEndsAt.Sub(now) <= 7*24*time.Hour {
			soon = append(soon, ending{b.Sub.TrialEndsAt, row})
		}
	}
	sort.SliceStable(soon, func(i, j int) bool { return soon[i].at.Before(soon[j].at) })
	for _, e := range soon {
		v.TrialsEnding = append(v.TrialsEnding, e.row)
	}
	v.Truncated = o.Businesses > len(o.Recent)
	v.Filters = []render.AdminFilter{{Key: "", Label: "All", Count: len(o.Recent)}}
	for _, st := range adminStages {
		if counts[st.key] > 0 {
			v.Filters = append(v.Filters, render.AdminFilter{Key: st.key, Label: st.label, Count: counts[st.key]})
		}
	}

	var emails []string
	for _, s := range o.Stuck {
		row := render.AdminStuckRow{Email: s.Email, When: adminWhen(s.CreatedAt, now, loc), Clicked: s.Verified, Step: "Never clicked the sign-in link"}
		if s.Verified {
			row.Step = "Clicked the link, didn't set up a business"
		}
		v.Stuck = append(v.Stuck, row)
		emails = append(emails, s.Email)
	}
	v.StuckEmails = strings.Join(emails, ", ")
	return v
}

// RetentionMonths is how many monthly paid cohorts the admin page lists.
const RetentionMonths = 12

// retentionRows lists the newest RetentionMonths paid cohorts, newest
// first, and a total over every cohort.
func retentionRows(cohorts []domain.PaidCohort) ([]render.AdminRetentionRow, render.AdminRetentionRow) {
	row := func(month string, c domain.PaidCohort) render.AdminRetentionRow {
		r := render.AdminRetentionRow{Month: month, Started: c.Started, Active: c.Active, PastDue: c.PastDue, Ended: c.Ended}
		if c.Started > 0 {
			r.Pct = c.Active * 100 / c.Started
		}
		return r
	}
	var rows []render.AdminRetentionRow
	var total domain.PaidCohort
	for i := len(cohorts) - 1; i >= 0; i-- {
		c := cohorts[i]
		if len(rows) < RetentionMonths {
			rows = append(rows, row(c.Month.Format("Jan 2006"), c))
		}
		total.Started += c.Started
		total.Active += c.Active
		total.PastDue += c.PastDue
		total.Ended += c.Ended
	}
	return rows, row("All months", total)
}

// cohortRow shows how many of a week's sign-ups reached each step.
func cohortRow(week string, c domain.ActivationCohort) render.AdminCohortRow {
	row := render.AdminCohortRow{Week: week, SignedUp: c.SignedUp}
	for _, n := range c.Reached {
		cell := render.AdminCohortCell{Count: n}
		if c.SignedUp > 0 {
			cell.Pct = n * 100 / c.SignedUp
			cell.Low = cell.Pct < 50
		}
		row.Steps = append(row.Steps, cell)
	}
	return row
}

var adminStages = []struct{ key, label string }{
	{"trial", "On trial"},
	{"trial_ended", "Trial ended"},
	{"paying", "Paying"},
	{"past_due", "Payment failed"},
	{"canceled", "Canceled"},
}

func adminStageLabel(stage string) string {
	for _, s := range adminStages {
		if s.key == stage {
			return s.label
		}
	}
	return stage
}

func adminBusinessRow(b domain.AdminBusiness, now time.Time, loc *time.Location) render.AdminBusinessRow {
	row := render.AdminBusinessRow{
		Name:     b.Name,
		Owner:    b.OwnerEmail,
		SignedUp: adminWhen(b.CreatedAt, now, loc),
		Stage:    b.Stage(now),
		Idle:     b.Staff+b.Products+b.Customers+b.Orders == 0,
		Progress: fmt.Sprintf("%d of %d steps", b.Activation.Done(), domain.ActivationStepCount),
	}
	if next, ok := b.Activation.Next(); ok {
		row.NextStep = domain.ActivationNext[next]
	}
	row.StageLabel = adminStageLabel(row.Stage)
	var about []string
	for _, s := range []string{b.Industry, b.TeamSize, b.State} {
		if s != "" {
			about = append(about, s)
		}
	}
	row.About = strings.Join(about, " · ")

	switch row.Stage {
	case "trial":
		days := b.Sub.TrialDaysLeft(now)
		row.Plan = "Trial · " + plural(days, "day") + " left"
	case "trial_ended":
		row.Plan = "Trial ended " + b.Sub.TrialEndsAt.In(loc).Format("Jan 2")
	default:
		row.Plan = adminPlanName(b.Sub)
		if b.Sub.PaymentMethod == domain.PayInPerson {
			row.Plan += " · in person"
			if b.Sub.PaidThrough != nil {
				row.Plan += " · paid through " + b.Sub.PaidThrough.UTC().Format("Jan 2")
			}
		} else {
			row.Plan += " · card"
		}
	}

	staff := strconv.Itoa(b.Staff) + " staff"
	row.Usage = strings.Join([]string{staff, plural(b.Products, "product"), plural(b.Customers, "customer"), plural(b.Orders, "order")}, " · ")
	if b.Members > 1 {
		row.Usage = plural(b.Members, "user") + " · " + row.Usage
	}
	if b.LastOrderAt != nil {
		row.LastOrder = "Last order " + adminWhen(*b.LastOrderAt, now, loc)
	}
	return row
}

func adminPlanName(s domain.Subscription) string {
	p, ok := domain.PlanByKey(s.Plan)
	if !ok {
		return "No plan"
	}
	if p.PerLocation && s.Locations > 1 {
		return fmt.Sprintf("%s × %d", p.Name, s.Locations)
	}
	return p.Name
}

// adminWhen is "today", "yesterday", "Dec 3" or "Dec 3, 2025".
func adminWhen(t, now time.Time, loc *time.Location) string {
	t, now = t.In(loc), now.In(loc)
	y1, m1, d1 := t.Date()
	y2, m2, d2 := now.Date()
	day := time.Date(y1, m1, d1, 0, 0, 0, 0, loc)
	today := time.Date(y2, m2, d2, 0, 0, 0, 0, loc)
	switch {
	case day.Equal(today):
		return "Today"
	case day.Equal(today.AddDate(0, 0, -1)):
		return "Yesterday"
	case y1 == y2:
		return t.Format("Jan 2")
	}
	return t.Format("Jan 2, 2006")
}

// csv downloads every listed business, for marketing follow-ups.
func (h *AdminHandler) csv(w http.ResponseWriter, r *http.Request) {
	o, err := h.Admin.Overview(r.Context())
	if err != nil {
		log.Println("❌ admin export:", err)
		http.Error(w, "The export can't be made right now. Try again in a minute.", http.StatusInternalServerError)
		return
	}
	now := time.Now().In(h.Loc)
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="aumkeeper-businesses-%s.csv"`, now.Format("2006-01-02")))
	writeAdminCSV(w, o.Recent, now, h.Loc)
}

func writeAdminCSV(w http.ResponseWriter, list []domain.AdminBusiness, now time.Time, loc *time.Location) {
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"Business", "Owner email", "Industry", "Team size", "State", "Signed up",
		"Stage", "Plan", "Users", "Staff", "Products", "Customers", "Orders", "Last order",
		"Activation steps", "Next step"})
	day := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.In(loc).Format("2006-01-02")
	}
	for _, b := range list {
		row := adminBusinessRow(b, now, loc)
		created := b.CreatedAt
		_ = cw.Write([]string{csvSafe(b.Name), csvSafe(b.OwnerEmail), csvSafe(b.Industry), csvSafe(b.TeamSize), csvSafe(b.State), day(&created),
			row.StageLabel, row.Plan, strconv.Itoa(b.Members), strconv.Itoa(b.Staff), strconv.Itoa(b.Products),
			strconv.Itoa(b.Customers), strconv.Itoa(b.Orders), day(b.LastOrderAt),
			strconv.Itoa(b.Activation.Done()), row.NextStep})
	}
	cw.Flush()
}

func (h *AdminHandler) growth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.Growth == nil {
		http.Error(w, "Growth metrics unavailable", http.StatusServiceUnavailable)
		return
	}
	counts, err := h.Growth(r.Context())
	if err != nil {
		http.Error(w, "Growth metrics unavailable", http.StatusServiceUnavailable)
		return
	}
	journey := ""
	if h.Funnel != nil {
		f, err := h.Funnel(r.Context())
		if err != nil {
			log.Println("❌ admin growth funnel:", err)
			journey = "<p>The funnel can't be loaded right now.</p>"
		} else {
			journey = funnelTable(f)
		}
	}
	if h.GoOnline != nil {
		f, err := h.GoOnline(r.Context())
		if err != nil {
			log.Println("❌ admin growth go-online funnel:", err)
			journey += "<p>The Go Online numbers can't be loaded right now.</p>"
		} else {
			journey += goOnlineTable(f)
		}
	}
	if h.Journey != nil {
		rows, err := h.Journey(r.Context())
		if err != nil {
			log.Println("❌ admin growth journey:", err)
			journey += "<p>Entry-path numbers can't be loaded right now.</p>"
		} else {
			journey += journeyTable(rows)
		}
	}
	if h.TaskTiming != nil {
		rows, err := h.TaskTiming(r.Context())
		if err != nil {
			log.Println("❌ admin growth task timing:", err)
			journey += "<p>Task timing can't be loaded right now.</p>"
		} else {
			journey += taskTimingTable(rows)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Mission 100</title>
  <style>
    body{margin:0;font:1rem/1.5 system-ui,sans-serif;color-scheme:light dark}
    main{box-sizing:border-box;max-width:46rem;margin:auto;padding:1rem;overflow-wrap:anywhere}
    dd{margin:0 0 1rem;font-variant-numeric:tabular-nums}
    .scroll{overflow-x:auto}
    table{border-collapse:collapse;width:100%%;font-variant-numeric:tabular-nums}
    th,td{padding:.4rem .5rem;text-align:right;border-bottom:1px solid GrayText}
    th:first-child,td:first-child{text-align:left}
    a{display:inline-flex;align-items:center;min-height:44px}
  </style>
</head>
<body>
<main>
  <h1>Mission 100</h1>
  <p>Target: 100 paying businesses. Recorded milestones only; historical events are not backfilled.</p>
  <dl>
    <dt>Workspaces created</dt><dd>%d</dd>
    <dt>First paid POS sales</dt><dd>%d</dd>
    <dt>In-person plan activations</dt><dd>%d</dd>
  </dl>
  <p>Plan activations are not independently verified cash receipts.</p>
  %s
  <a href="/admin">Back to administration</a>
</main>
</body>
</html>`, counts[0], counts[1], counts[2], journey)
}

// taskTimingTable shows the Aum Direct benchmark tasks (#1224): medians
// over finished runs, with every count shown so a small sample is never
// read as proof.
func taskTimingTable(rows []growth.TaskRow) string {
	var b strings.Builder
	b.WriteString(`<h2>Task timing (Aum Direct)</h2>
  <p>Consented test sessions started on <a href="/measure">/measure</a>. Times and taps are medians of finished attempts. Learning is the median of each participant's second-attempt time divided by their first. Small samples are not statistical proof.</p>`)
	if len(rows) == 0 {
		b.WriteString(`<p>No timed tasks yet.</p>`)
		return b.String()
	}
	b.WriteString(`<div class="scroll"><table>
  <thead><tr><th scope="col">Task</th><th scope="col">Method</th><th scope="col">People</th><th scope="col">Attempts</th><th scope="col">Finished</th><th scope="col">Given up</th><th scope="col">Median time</th><th scope="col">Median taps</th><th scope="col">Errors</th><th scope="col">Learning</th></tr></thead><tbody>`)
	for _, r := range rows {
		secs, taps, learn := "—", "—", "—"
		if r.Finished > 0 {
			secs = fmt.Sprintf("%.1f s", r.MedianSeconds)
			taps = strconv.FormatFloat(r.MedianTaps, 'f', -1, 64)
		}
		if r.Learning > 0 {
			learn = fmt.Sprintf("%.2f", r.Learning)
		}
		fmt.Fprintf(&b, `<tr><td>%s</td><td>%s</td><td>%d</td><td>%d</td><td>%d (%d%%)</td><td>%d</td><td>%s</td><td>%s</td><td>%d</td><td>%s</td></tr>`,
			html.EscapeString(r.Label), html.EscapeString(r.Method), r.Participants, r.Runs, r.Finished, r.Completion(), r.Abandoned, secs, taps, r.Errors, learn)
	}
	b.WriteString(`</tbody></table></div>`)
	return b.String()
}

// funnelTable shows the journey from a visit to a paying business (#939),
// each stage with the share of the stage before that reached it.
func funnelTable(f growth.Funnel) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<h2>Funnel</h2>
  <p>Last %d days. Visits are anonymous browser tabs. Sign-ups are people who signed up themselves, not invited teammates. Businesses, first sales and paying businesses are businesses set up in the window; paying means a paid plan was activated.</p>
  <div class="scroll"><table>
  <thead><tr><th scope="col">Stage</th><th scope="col">Count</th><th scope="col">Of the stage before</th></tr></thead><tbody>`, growth.ReportDays)
	for _, s := range f.Stages() {
		rate := "—"
		if s.HasRate {
			rate = fmt.Sprintf("%d%%", s.Rate)
		}
		fmt.Fprintf(&b, `<tr><td>%s</td><td>%d</td><td>%s</td></tr>`, html.EscapeString(s.Name), s.Count, rate)
	}
	b.WriteString(`</tbody></table></div>`)
	return b.String()
}

// goOnlineTable shows how many new businesses reach each Go Online step
// (#1204) and how fast: the target is online within 60 seconds of the
// sign-in link. Businesses that stop before a step are the abandonment.
func goOnlineTable(f repository.OnboardingFunnel) string {
	median := "—"
	if f.Timed > 0 {
		median = fmt.Sprintf("%d s", f.MedianSecondsOnline)
	}
	return fmt.Sprintf(`<h2>Go Online</h2>
  <p>Businesses set up in the last %d days. Went online counts every way of publishing (only the Go online tap for businesses set up before Dec 29, 2026); times run from the sign-in link to the Go online tap.</p>
  <div class="scroll"><table>
  <thead><tr><th scope="col">Step</th><th scope="col">Businesses</th></tr></thead><tbody>
  <tr><td>Named the business</td><td>%d</td></tr>
  <tr><td>Took a product photo</td><td>%d</td></tr>
  <tr><td>Went online</td><td>%d</td></tr>
  <tr><td>Went online within 60 s</td><td>%d</td></tr>
  <tr><td>Median time to online</td><td>%s</td></tr>
  </tbody></table></div>`, growth.ReportDays, f.Created, f.PhotoTaken, f.WentOnline, f.WithinTarget, median)
}

// journeyTable shows conversion by entry path. The three groups are kept
// apart: anonymous visits are counts of browser tabs, not people; activation
// and paid columns count businesses set up in the same window.
func journeyTable(rows []growth.PathRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<h2>Conversion by entry path</h2>
  <p>Last %d days. Visits, demos and tools are anonymous counts, one per browser tab, and skip visitors who ask not to be measured. Businesses, first sales and plans activated are businesses set up in the window; businesses set up before this was recorded are under "unknown".</p>
  <div class="scroll"><table>
  <thead><tr><th scope="col">Entry path</th><th scope="col">Visits</th><th scope="col">Demo done</th><th scope="col">Tool result</th><th scope="col">Businesses</th><th scope="col">First sale</th><th scope="col">Plan activated</th></tr></thead><tbody>`, growth.ReportDays)
	for _, r := range rows {
		fmt.Fprintf(&b, `<tr><td>%s</td><td>%d</td><td>%d</td><td>%d</td><td>%d</td><td>%d (%d%%)</td><td>%d (%d%%)</td></tr>`,
			html.EscapeString(r.Path), r.Visits, r.DemosCompleted, r.ToolsCompleted, r.Workspaces,
			r.FirstSales, growth.Rate(r.FirstSales, r.Workspaces), r.PlansActivated, growth.Rate(r.PlansActivated, r.Workspaces))
	}
	if len(rows) == 0 {
		b.WriteString(`<tr><td colspan="7">No events recorded yet.</td></tr>`)
	}
	b.WriteString(`</tbody></table></div>`)
	return b.String()
}

// liveStores answers GET /admin/stores/live.json (#1198): every published
// store's address and last change, for staff tooling that verifies new
// customer stores. No owner, contact or business details.
func (h *AdminHandler) liveStores(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	if h.LiveStores == nil {
		http.Error(w, "Live stores unavailable", http.StatusServiceUnavailable)
		return
	}
	stores, err := h.LiveStores(r.Context())
	if err != nil {
		log.Print("admin live stores unavailable")
		http.Error(w, "Live stores unavailable", http.StatusServiceUnavailable)
		return
	}
	type row struct {
		Slug    string `json:"slug"`
		Updated string `json:"updated_at"`
	}
	out := make([]row, 0, len(stores))
	for _, s := range stores {
		out = append(out, row{Slug: s.Slug, Updated: s.Updated.UTC().Format(time.RFC3339)})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
