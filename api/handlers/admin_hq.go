package handlers

import (
	"fmt"
	"html"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/hq"
)

// headquarters shows staff the portfolio register (#1144, HQ-02): AumKeeper's
// own programs, milestones and issues, with a status on every row. It only
// reads, and what it reads is a file built into the app (internal/hq): it
// makes no database query and shows no business's records.
//
// This is the platform plane. Being AumKeeper staff opens no business from
// here. The only way into a business is that business's own pages, for an
// account that belongs to it, so the page offers that one choice and only
// to such an account.
func (h *AdminHandler) headquarters(w http.ResponseWriter, _ *http.Request, acct domain.Account) {
	w.Header().Set("Cache-Control", "no-store")
	reg, err := hq.Load()
	if err != nil {
		log.Println("❌ admin headquarters:", err)
		http.Error(w, "The register can't be shown right now. Nothing was changed.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, headquartersPage(reg, acct))
}

func headquartersPage(reg hq.Register, acct domain.Account) string {
	var b strings.Builder
	esc := html.EscapeString
	b.WriteString(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="robots" content="noindex">
  <title>Headquarters</title>
  <style>
    body{margin:0;font:1rem/1.5 system-ui,sans-serif;color-scheme:light dark}
    main{box-sizing:border-box;max-width:56rem;margin:auto;padding:1rem;overflow-wrap:anywhere}
    details,.row{margin:.25rem 0 .25rem .5rem;padding-left:.5rem;border-left:2px solid GrayText}
    main>section>details{margin-left:0}
    summary,.head{margin:0;padding:.65rem 0}
    summary{cursor:pointer}
    .lvl{font-size:.875rem}
    .st{white-space:nowrap}
    .st::before{content:"["}
    .st::after{content:"]"}
    dl{margin:0 0 .5rem}
    dt{font-weight:600;font-size:.875rem}
    dd{margin:0 0 .35rem}
    a{display:inline-flex;align-items:center;min-height:44px}
    .tally{margin:0 0 .5rem;font-size:.875rem}
  </style>
</head>
<body>
<main>
  <h1>Headquarters</h1>
  <p>AumKeeper's own programs, milestones and issues on one page. Read-only. Only AumKeeper staff can open it.</p>
  <section aria-labelledby="hq-plane">
  <h2 id="hq-plane">Where you are</h2>
  <p><strong>Platform administration.</strong> No business is open. This page reads no business's records, and being a platform administrator opens none: a business is opened only through its own pages, by an account that belongs to it.</p>
`)
	twoFactor := "off"
	if acct.TwoFactorOn {
		twoFactor = "on"
	}
	fmt.Fprintf(&b, "  <p>Signed in as %s. Two-factor sign-in on this account: <strong>%s</strong>.</p>\n", esc(acct.User.Email), twoFactor)
	if ws := acct.Workspace; ws != nil && !acct.IsStore() {
		role := acct.Role
		if role == "" {
			role = "member"
		}
		fmt.Fprintf(&b, `  <p>This account also belongs to one business, as its %s. Opening it leaves platform administration.</p>
  <p><a href="/dashboard">Open %s</a></p>
`, esc(role), esc(ws.Name))
	} else {
		b.WriteString("  <p>This account belongs to no business, so it can open no business's records.</p>\n")
	}
	b.WriteString("  </section>\n")

	fmt.Fprintf(&b, `  <section aria-labelledby="hq-register">
  <h2 id="hq-register">Portfolio register</h2>
  <p>As of %s. Written from %s. It is a file in the repository: it does not update itself.</p>
  <p><strong>Unknown</strong> means nobody has recorded evidence. It never means done. Merged, deployed, verified on production and accepted by an owner are four different things, and each of them links to where it can be checked.</p>
`, esc(reg.AsOf.UTC().Format("2 January 2006, 15:04 UTC")), esc(reg.Source))
	hqNode(&b, reg.Root, 0)
	b.WriteString(`  </section>
  <a href="/admin">Back to administration</a>
</main>
</body>
</html>`)
	return b.String()
}

// hqNode writes one row and the rows under it. A row with rows under it
// can be opened and closed; the top two levels start open.
func hqNode(b *strings.Builder, n hq.Node, depth int) {
	esc := html.EscapeString
	var head strings.Builder
	fmt.Fprintf(&head, `<span class="lvl">%s</span> `, esc(n.Level.Label()))
	if n.Key != "" {
		fmt.Fprintf(&head, "<strong>%s</strong> ", esc(n.Key))
	}
	fmt.Fprintf(&head, `%s <strong class="st">%s</strong>`, esc(n.Title), esc(n.Status.Label()))

	if len(n.Children) == 0 {
		fmt.Fprintf(b, "  <div class=\"row\"><p class=\"head\">%s</p>\n", head.String())
		hqFacts(b, n)
		b.WriteString("  </div>\n")
		return
	}
	open := ""
	if depth < 2 {
		open = " open"
	}
	fmt.Fprintf(b, "  <details%s><summary>%s</summary>\n", open, head.String())
	hqFacts(b, n)
	if tally := hqTally(n); tally != "" {
		fmt.Fprintf(b, "  <p class=\"tally\">%s</p>\n", esc(tally))
	}
	for _, c := range n.Children {
		hqNode(b, c, depth+1)
	}
	b.WriteString("  </details>\n")
}

// hqFacts writes what is recorded about a row. A fact that is not recorded
// is left out, except the blocker of a blocked row, which the register
// always has.
func hqFacts(b *strings.Builder, n hq.Node) {
	esc := html.EscapeString
	var facts strings.Builder
	fact := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&facts, "    <dt>%s</dt><dd>%s</dd>\n", name, value)
		}
	}
	fact("Blocked by", esc(n.Blocker))
	fact("Held by", esc(n.Owner))
	if u := n.IssueURL(); u != "" {
		fact("Issue", fmt.Sprintf(`<a href="%s" rel="noopener">#%d</a>`, esc(u), n.Issue))
	}
	if u := n.PullURL(); u != "" {
		fact("Pull request", fmt.Sprintf(`<a href="%s" rel="noopener">#%d</a>`, esc(u), n.Pull))
	}
	fact("Waits for", esc(strings.Join(n.DependsOn, ", ")))
	fact("Budget", esc(n.Budget))
	fact("Note", esc(n.Note))
	if len(n.Evidence) > 0 {
		links := make([]string, 0, len(n.Evidence))
		for _, e := range n.Evidence {
			links = append(links, fmt.Sprintf(`<a href="%s" rel="noopener">%s</a>`, esc(e.URL), esc(e.Label)))
		}
		fact("Evidence", strings.Join(links, "<br>"))
	}
	if facts.Len() > 0 {
		fmt.Fprintf(b, "  <dl>\n%s  </dl>\n", facts.String())
	}
}

// hqTally counts the rows directly under a row by status, in words.
func hqTally(n hq.Node) string {
	tally := n.Tally()
	var parts []string
	for _, s := range hq.Statuses {
		if c := tally[s]; c > 0 {
			parts = append(parts, strconv.Itoa(c)+" "+strings.ToLower(s.Label()))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "Directly below: " + strings.Join(parts, ", ") + "."
}
