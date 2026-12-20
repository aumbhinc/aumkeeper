package handlers

import (
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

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
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, successPage(list, truncated, time.Now(), loc))
}

func successPage(list []success.Customer, truncated bool, now time.Time, loc *time.Location) string {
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
	meta := []string{c.Stage.Label() + " since " + adminWhen(c.StageSince, now, loc)}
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
