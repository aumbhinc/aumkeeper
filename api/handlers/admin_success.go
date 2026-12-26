package handlers

import (
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/aumai"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/success"
)

// success is the Founder Customer Success Command Center (#1192): every
// business's lifecycle stage, what is in its way and the next action, with
// businesses that need a person first. Read only; it sends nothing.
func (h *AdminHandler) success(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.Success == nil {
		http.Error(w, "Customer success is unavailable", http.StatusServiceUnavailable)
		return
	}
	list, truncated, err := h.Success(r.Context())
	if err != nil {
		log.Println("❌ admin success:", err)
		http.Error(w, "Customer success can't be loaded right now. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	loc := h.Loc
	if loc == nil {
		loc = time.UTC
	}
	var inbox *aumai.Inbox
	inboxErr := false
	if h.Incidents != nil {
		in, err := h.Incidents(r.Context())
		if err != nil {
			log.Println("❌ admin success: aum ai inbox:", err)
			inboxErr = true
		} else {
			inbox = &in
		}
	}
	var weeks []success.Week
	weeksErr := h.SuccessWeeks == nil
	if h.SuccessWeeks != nil {
		if weeks, err = h.SuccessWeeks(r.Context()); err != nil {
			log.Println("❌ admin success: weekly:", err)
			weeksErr = true
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, successPage(list, truncated, weeks, weeksErr, inbox, inboxErr, time.Now(), loc))
}

// incidentAct handles POST /admin/success/incidents/{id}/{acknowledge|close}.
// It changes only the incident: no approval, message or deploy follows.
func (h *AdminHandler) incidentAct(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.IncidentAct == nil {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/admin/success/incidents/"), "/")
	if len(parts) != 2 || (parts[1] != "acknowledge" && parts[1] != "close") {
		http.NotFound(w, r)
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	switch err := h.IncidentAct(r.Context(), id, parts[1], int64(acct.User.ID)); {
	case errors.Is(err, aumai.ErrNoChange):
		// Already done or already resolved: show the current state.
	case err != nil:
		log.Println("❌ admin success: incident action:", err)
		http.Error(w, "That couldn't be saved. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, "/admin/success#incident-"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

func successPage(list []success.Customer, truncated bool, weeks []success.Week, weeksErr bool, inbox *aumai.Inbox, inboxErr bool, now time.Time, loc *time.Location) string {
	sum := success.Summarize(list)
	var b strings.Builder
	b.WriteString(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Customer Success</title>
  <style>
    body{margin:0;font:1rem/1.5 system-ui,sans-serif;color-scheme:light dark}
    main{box-sizing:border-box;max-width:46rem;margin:auto;padding:1rem;overflow-wrap:anywhere}
    .stages{display:flex;flex-wrap:wrap;gap:.4rem;padding:0;list-style:none}
    .stages li{border:1px solid GrayText;border-radius:.5rem;padding:.25rem .6rem;font-variant-numeric:tabular-nums}
    .card{border:1px solid GrayText;border-radius:.6rem;padding:.75rem;margin:.6rem 0}
    .card.person{border:2px solid #c0392b}
    .card.stalled{border:2px solid #d4a017}
    .card h3{margin:0 0 .25rem;font-size:1.05rem}
    .meta{margin:0;color:GrayText;font-size:.9rem}
    .why{margin:.3rem 0 0;font-weight:600;color:#c0392b}
    .obstacle{margin:.3rem 0 0}
    .next{margin:.3rem 0 0;font-weight:600}
    a{display:inline-flex;align-items:center;min-height:44px}
    .card.critical{border:2px solid #c0392b}
    .tag{display:inline-block;border:1px solid GrayText;border-radius:.4rem;padding:0 .4rem;font-size:.8rem;margin-right:.3rem}
    .acts{display:flex;flex-wrap:wrap;gap:.5rem;margin-top:.5rem}
    .acts button{min-height:44px;padding:0 .9rem;font:inherit}
    details{margin-top:.4rem}
    .scroll{overflow-x:auto}
    table{border-collapse:collapse;width:100%;font-variant-numeric:tabular-nums}
    th,td{padding:.4rem .5rem;text-align:right;vertical-align:top;border-bottom:1px solid GrayText}
    th:first-child,td:first-child{text-align:left}
    pre{white-space:pre-wrap;font-size:.85rem}
  </style>
</head>
<body>
<main>
  <h1>Customer Success</h1>
  <p>Every business on the path from sign-up to first sale and growth, read from its own records. Businesses that need a person come first; nobody should stay stuck without being seen. This page only reads; it sends nothing to customers.</p>
`)
	fmt.Fprintf(&b, "  <p><strong>%d need a person</strong> · %d stalled (no progress for %s or more) · %d businesses</p>\n",
		sum.NeedsPerson, sum.Stalled, success.Ago(success.StallAfter), len(list))
	b.WriteString(`  <ul class="stages" aria-label="Businesses by stage">`)
	for _, st := range success.Stages() {
		fmt.Fprintf(&b, `<li>%s <strong>%d</strong></li>`, html.EscapeString(st.Label()), sum.Count(st))
	}
	b.WriteString("</ul>\n")
	if truncated {
		fmt.Fprintf(&b, "  <p>Showing the newest %d businesses.</p>\n", success.Limit)
	}

	b.WriteString(inboxSection(inbox, inboxErr, now, loc))
	b.WriteString(weeksSection(weeks, weeksErr))

	groups := []struct {
		title string
		keep  func(success.Customer) bool
		empty string
	}{
		{"Needs a person", func(c success.Customer) bool { return c.NeedsPerson }, "Nobody needs a person right now."},
		{"Stalled", func(c success.Customer) bool { return !c.NeedsPerson && c.Stalled }, "No stalled businesses."},
		{"Moving", func(c success.Customer) bool { return !c.NeedsPerson && !c.Stalled }, "No businesses yet."},
	}
	for _, g := range groups {
		fmt.Fprintf(&b, "  <h2>%s</h2>\n", g.title)
		n := 0
		for _, c := range list {
			if g.keep(c) {
				b.WriteString(successCard(c, now, loc))
				n++
			}
		}
		if n == 0 {
			fmt.Fprintf(&b, "  <p>%s</p>\n", g.empty)
		}
	}
	b.WriteString(`  <a href="/admin">Back to administration</a>
</main>
</body>
</html>`)
	return b.String()
}

func successCard(c success.Customer, now time.Time, loc *time.Location) string {
	class := "card"
	switch {
	case c.NeedsPerson:
		class += " person"
	case c.Stalled:
		class += " stalled"
	}
	name := c.Name
	if strings.TrimSpace(name) == "" {
		name = fmt.Sprintf("Business %d", c.WorkspaceID)
	}
	var b strings.Builder
	fmt.Fprintf(&b, `  <section class="%s"><h3>%s</h3>`, class, html.EscapeString(name))
	// When a business went online comes from its record only: a product's
	// creation time, which orders the list, is not shown as that.
	stage := c.Stage.Label() + " since " + adminWhen(c.StageSince, now, loc)
	if c.Stage == success.Online || c.Stage == success.Live {
		stage = c.Stage.Label()
		if c.Stage == success.Live && c.WentOnlineAt != nil {
			stage += " since " + adminWhen(*c.WentOnlineAt, now, loc)
		}
	}
	meta := []string{stage}
	if c.Idle > 0 {
		meta = append(meta, "last activity "+success.Ago(c.Idle)+" ago")
	}
	if c.Industry != "" {
		meta = append(meta, c.Industry)
	}
	if c.OwnerEmail != "" {
		meta = append(meta, c.OwnerEmail)
	}
	fmt.Fprintf(&b, `<p class="meta">%s</p>`, html.EscapeString(strings.Join(meta, " · ")))
	b.WriteString(timesLine(c.Signals))
	if c.Why != "" {
		fmt.Fprintf(&b, `<p class="why">%s</p>`, html.EscapeString(c.Why))
	}
	if c.Obstacle != "" {
		fmt.Fprintf(&b, `<p class="obstacle">In the way: %s</p>`, html.EscapeString(c.Obstacle))
	}
	if c.Next != "" {
		fmt.Fprintf(&b, `<p class="next">Next: %s</p>`, html.EscapeString(c.Next))
	}
	// A draft for the founder to review and send from their own mail app.
	// Nothing is sent from here.
	if subject, body, ok := success.OwnerDraft(c); ok && c.OwnerEmail != "" && (c.NeedsPerson || c.Stalled) {
		href := "mailto:" + url.PathEscape(c.OwnerEmail) + "?subject=" + url.PathEscape(subject) + "&body=" + url.PathEscape(body)
		fmt.Fprintf(&b, `<a href="%s">Email the owner a draft about this</a>`, html.EscapeString(href))
	}
	b.WriteString("</section>\n")
	return b.String()
}

// inboxSection is Aum AI's Action Required inbox (#1201, #1199): founder
// decisions and critical incidents first, then other open incidents, then
// what was resolved in the last 24 hours and how.
func inboxSection(in *aumai.Inbox, failed bool, now time.Time, loc *time.Location) string {
	var b strings.Builder
	b.WriteString("  <h2>Action required</h2>\n")
	switch {
	case failed:
		b.WriteString("  <p>Aum AI's incidents can't be loaded right now. The businesses below are still current.</p>\n")
		return b.String()
	case in == nil:
		b.WriteString("  <p>Aum AI is not connected on this server.</p>\n")
		return b.String()
	}
	m := in.Metrics
	last := "not run yet"
	if m.LastRun != nil {
		last = "last check " + success.Ago(now.Sub(*m.LastRun)) + " ago"
	}
	mean := "none yet"
	if m.MeanResolve > 0 {
		mean = success.Ago(m.MeanResolve)
	}
	fmt.Fprintf(&b, "  <p>Aum AI (%s): <strong>%d open</strong>, %d critical · resolved in 7 days: %d (mean %s) · came back in 7 days: %d</p>\n",
		html.EscapeString(last), m.Open, m.Critical, m.Resolved7d, html.EscapeString(mean), m.Recurred7d)
	if len(in.Action) == 0 {
		b.WriteString("  <p>Nothing needs your decision right now.</p>\n")
	}
	for _, i := range in.Action {
		b.WriteString(incidentCard(i, true, now, loc))
	}
	if len(in.Others) > 0 {
		b.WriteString("  <h3>Being handled by engineering or the owner</h3>\n")
		for _, i := range in.Others {
			b.WriteString(incidentCard(i, false, now, loc))
		}
	}
	if len(in.Resolved) > 0 {
		b.WriteString("  <h3>Resolved in the last 24 hours</h3>\n")
		for _, i := range in.Resolved {
			how := "verified cleared from the business's records"
			if i.Resolution == "founder_closed" {
				how = "closed by the founder as an exception"
			}
			fmt.Fprintf(&b, `  <p id="incident-%d">%s · %s: %s, %s.</p>`+"\n", i.ID,
				html.EscapeString(businessName(i)), html.EscapeString(i.Rule().Problem), html.EscapeString(how),
				html.EscapeString(adminWhen(*i.ResolvedAt, now, loc)))
		}
	}
	return b.String()
}

func businessName(i aumai.Incident) string {
	if strings.TrimSpace(i.Business) == "" {
		return fmt.Sprintf("Business %d", i.WorkspaceID)
	}
	return i.Business
}

func incidentCard(i aumai.Incident, action bool, now time.Time, loc *time.Location) string {
	r := i.Rule()
	class := "card"
	if i.Severity == aumai.Critical {
		class += " critical"
	}
	who := map[aumai.Owner]string{aumai.Founder: "Your decision", aumai.Engineering: "Engineering", aumai.Customer: "Business owner"}[i.Owner]
	var b strings.Builder
	fmt.Fprintf(&b, `  <section class="%s" id="incident-%d"><h3>%s</h3>`, class, i.ID, html.EscapeString(businessName(i)))
	fmt.Fprintf(&b, `<p><span class="tag">%s</span><span class="tag">%s</span><span class="tag">%s</span></p>`,
		html.EscapeString(string(i.Severity)), html.EscapeString(who), html.EscapeString(i.Status))
	meta := "Found " + adminWhen(i.DetectedAt, now, loc) + " · open " + success.Ago(now.Sub(i.DetectedAt))
	if i.Checkpoints > 0 && i.LastCheckpoint != nil {
		meta += fmt.Sprintf(" · %d checkpoints, last %s ago", i.Checkpoints, success.Ago(now.Sub(*i.LastCheckpoint)))
	}
	fmt.Fprintf(&b, `<p class="meta">%s</p>`, html.EscapeString(meta))
	fmt.Fprintf(&b, `<p class="why">%s</p><p class="obstacle">Impact: %s</p>`, html.EscapeString(r.Problem), html.EscapeString(r.Impact))
	fmt.Fprintf(&b, `<p class="next">Minimum action: %s</p>`, html.EscapeString(r.Action))
	fmt.Fprintf(&b, `<p>Recommended: %s. Risk: %s.</p>`, html.EscapeString(r.Recommend), html.EscapeString(r.Risk))
	fmt.Fprintf(&b, `<p class="meta">Resolved when: %s (checked by Aum AI every minute)</p>`, html.EscapeString(r.Clears))
	if i.IssueURL != "" {
		fmt.Fprintf(&b, `<p><a href="%s">Engineering issue</a></p>`, html.EscapeString(i.IssueURL))
	}
	if i.Owner == aumai.Engineering {
		d := i.Draft()
		fmt.Fprintf(&b, `<details><summary>Sanitized issue draft</summary><p><strong>%s</strong></p><pre>%s</pre></details>`,
			html.EscapeString(d.Title), html.EscapeString(d.Body))
	}
	if action {
		b.WriteString(`<div class="acts">`)
		if i.Status == "open" {
			fmt.Fprintf(&b, `<form method="post" action="/admin/success/incidents/%d/acknowledge"><button>Acknowledge</button></form>`, i.ID)
		}
		fmt.Fprintf(&b, `<form method="post" action="/admin/success/incidents/%d/close"><button>Close as exception</button></form>`, i.ID)
		b.WriteString(`</div>`)
	}
	b.WriteString("</section>\n")
	return b.String()
}

// timesLine is how long one business took from registration to each step.
func timesLine(s success.Signals) string {
	switch {
	case s.Unclaimed:
		return `<p class="meta">Prepared by our team and not registered yet, so there are no times.</p>`
	case s.StaffPrepared:
		return `<p class="meta">Prepared by our team before the owner registered, so there are no times.</p>`
	}
	product, online, sale := s.Times()
	if s.WentOnlineAt == nil && s.OnlineNow() {
		online += " (online now)"
	}
	return fmt.Sprintf(`<p class="meta">From registration: first product %s · went online %s · first paid sale %s</p>`,
		html.EscapeString(product), html.EscapeString(online), html.EscapeString(sale))
}

// weeksSection is the activation summary by registration week (#1671).
func weeksSection(weeks []success.Week, failed bool) string {
	var b strings.Builder
	b.WriteString("  <h2>Registration to first sale, by week</h2>\n")
	switch {
	case failed:
		b.WriteString("  <p>The weekly numbers can't be loaded right now.</p>\n")
		return b.String()
	case len(weeks) == 0:
		fmt.Fprintf(&b, "  <p>No businesses registered in the last %d weeks.</p>\n", success.Weeks)
		return b.String()
	}
	fmt.Fprintf(&b, "  <p>The last %d weeks, each starting Monday (UTC). Each step shows how many businesses reached it and the median time from registration over those with a recorded time. Weeks with no registrations are left out, as are businesses our team prepared.</p>\n", success.Weeks)
	fmt.Fprintf(&b, "  <div class=\"scroll\"><table><tr><th>Week of</th><th>Registered</th><th>Added a product</th><th>Went online</th><th>First paid sale</th><th>Sale within %s</th></tr>\n",
		success.Took(success.Target))
	step := func(s success.Step) string {
		switch {
		case s.Reached == 0:
			return "0"
		case s.Timed == 0:
			return fmt.Sprintf("%d<br>time not recorded", s.Reached)
		}
		return fmt.Sprintf("%d<br>median %s (of %d)", s.Reached, html.EscapeString(success.Took(s.Median)), s.Timed)
	}
	for _, w := range weeks {
		fmt.Fprintf(&b, "  <tr><td>%s</td><td>%d</td><td>%s</td><td>%s</td><td>%s</td><td>%d</td></tr>\n",
			w.Start.Format("Jan 2"), w.Registered, step(w.Product), step(w.Online), step(w.PaidSale), w.WithinTarget)
	}
	b.WriteString("  </table></div>\n")
	return b.String()
}
