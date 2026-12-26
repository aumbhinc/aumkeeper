package handlers

import (
	"fmt"
	"html"
	"log"
	"net/http"
	"strings"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

// aiEconomics shows staff this UTC month's AI spending per business,
// workflow and model against plan revenue (#1093). It only reads.
func (h *AdminHandler) aiEconomics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	e, err := h.Admin.AIEconomics(r.Context())
	if err != nil {
		log.Println("❌ admin ai economics:", err)
		http.Error(w, "AI spending can't be loaded right now. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, aiEconomicsPage(e, h.PricedModel))
}

// usd formats AumKeeper's cents as US dollars on staff's own page, with a
// minus sign when negative.
func usd(cents int64) string { return currency.PlatformFor("").Plain(cents) }

// milliUSD formats millicents as dollars to a tenth of a cent, rounded up,
// for per-call costs that are often under a cent.
func milliUSD(m int64) string {
	tenths := (m + 99) / 100 // tenths of a cent
	return fmt.Sprintf("%s%d.%03d", currency.PlatformFor("").Symbol(), tenths/1000, tenths%1000)
}

func basisPoints(bp int64) string { return fmt.Sprintf("%d.%02d%%", bp/100, bp%100) }

func aiEconomicsPage(e domain.AIEconomics, priced func(string) bool) string {
	var b strings.Builder
	esc := html.EscapeString
	month := e.MonthStart.Format("January 2006")
	fmt.Fprintf(&b, `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>AI spending</title>
  <style>
    body{margin:0;font:1rem/1.5 system-ui,sans-serif;color-scheme:light dark}
    main{box-sizing:border-box;max-width:56rem;margin:auto;padding:1rem;overflow-wrap:anywhere}
    dd{margin:0 0 1rem;font-variant-numeric:tabular-nums}
    .scroll{overflow-x:auto}
    table{border-collapse:collapse;width:100%%;font-variant-numeric:tabular-nums}
    th,td{padding:.4rem .5rem;text-align:right;border-bottom:1px solid GrayText}
    th:first-child,td:first-child{text-align:left}
    strong.flag{color:#b42318}
    a{display:inline-flex;align-items:center;min-height:44px}
  </style>
</head>
<body>
<main>
  <h1>AI spending, %s</h1>
  <p>Month to date, in UTC, set against a full month of plan revenue. Costs are estimates from the price table AumKeeper uses for its AI caps, rounded up; they are not the model provider's invoice.</p>
  <dl>
    <dt>AI cost so far</dt><dd>%s</dd>
    <dt>Plan revenue this month (%d paying)</dt><dd>%s</dd>
    <dt>Revenue left after AI</dt><dd>%s</dd>
    <dt>AI not covered by a paid plan</dt><dd>%s (Free, trials, early access and the public website helper)</dd>
  </dl>
`, esc(month), usd(domain.CentsUp(e.TotalMillicents())), e.PayingBusinesses, usd(e.RevenueCents),
		usd(e.MarginAfterAICents()), usd(domain.CentsUp(e.UnfundedMillicents())))

	if priced != nil {
		var fallback []string
		for _, m := range e.Models {
			if !priced(m.Model) {
				fallback = append(fallback, m.Model)
			}
		}
		if len(fallback) > 0 {
			fmt.Fprintf(&b, `  <p><strong class="flag">Priced at the fallback rate:</strong> %s. <code>AI_PRICES</code> has no price for these models, so their cost is deliberately overstated. Set their real prices to see the true cost.</p>
`, esc(strings.Join(fallback, ", ")))
		}
	}

	fmt.Fprintf(&b, `  <h2>By business</h2>
  <p>Flagged when a paying business's AI cost reaches %s of its monthly plan revenue.</p>
  <div class="scroll"><table>
  <thead><tr><th scope="col">Business</th><th scope="col">Plan</th><th scope="col">Calls</th><th scope="col">AI cost</th><th scope="col">Plan revenue</th><th scope="col">Share</th></tr></thead><tbody>
`, basisPoints(domain.AICostAlertBasisPoints))
	for _, c := range e.Businesses {
		plan, share := "Pays nothing", "—"
		if p, ok := domain.PlanByKey(c.Plan); ok {
			plan = p.Name
		}
		if bp, ok := c.CostShareBasisPoints(); ok {
			share = basisPoints(bp)
			if c.Alert() {
				share = `<strong class="flag">` + share + `</strong>`
			}
		}
		fmt.Fprintf(&b, "  <tr><td>%s</td><td>%s</td><td>%d</td><td>%s</td><td>%s</td><td>%s</td></tr>\n",
			esc(c.Name), esc(plan), c.Calls, usd(domain.CentsUp(c.Millicents)), usd(c.RevenueCents), share)
	}
	if e.PublicCalls > 0 {
		fmt.Fprintf(&b, "  <tr><td>Public website helper</td><td>No business</td><td>%d</td><td>%s</td><td>%s</td><td>—</td></tr>\n",
			e.PublicCalls, usd(domain.CentsUp(e.PublicMillicents)), usd(0))
	}
	if len(e.Businesses) == 0 && e.PublicCalls == 0 {
		b.WriteString("  <tr><td colspan=\"6\">No AI calls this month.</td></tr>\n")
	}
	b.WriteString("  </tbody></table></div>\n")

	fmt.Fprintf(&b, `  <h2>By workflow</h2>
  <p>A repeat is a call within %d seconds of the previous one for the same business and workflow. Many repeats suggest the same work is being processed again.</p>
  <div class="scroll"><table>
  <thead><tr><th scope="col">Workflow</th><th scope="col">Calls</th><th scope="col">AI cost</th><th scope="col">Per call</th><th scope="col">Repeats</th></tr></thead><tbody>
`, int(domain.AIRepeatWindow.Seconds()))
	for _, f := range e.Features {
		fmt.Fprintf(&b, "  <tr><td>%s</td><td>%d</td><td>%s</td><td>%s</td><td>%d</td></tr>\n",
			esc(f.Feature), f.Calls, usd(domain.CentsUp(f.Millicents)), milliUSD(f.MillicentsPerCall()), f.Repeats)
	}
	if len(e.Features) == 0 {
		b.WriteString("  <tr><td colspan=\"5\">No AI calls this month.</td></tr>\n")
	}
	b.WriteString("  </tbody></table></div>\n")

	b.WriteString(`  <h2>By model</h2>
  <div class="scroll"><table>
  <thead><tr><th scope="col">Model</th><th scope="col">Calls</th><th scope="col">AI cost</th><th scope="col">Price</th></tr></thead><tbody>
`)
	for _, m := range e.Models {
		price := "unknown"
		if priced != nil {
			price = "configured"
			if !priced(m.Model) {
				price = "fallback"
			}
		}
		name := m.Model
		if name == "" {
			name = "(not recorded)"
		}
		fmt.Fprintf(&b, "  <tr><td>%s</td><td>%d</td><td>%s</td><td>%s</td></tr>\n",
			esc(name), m.Calls, usd(domain.CentsUp(m.Millicents)), price)
	}
	if len(e.Models) == 0 {
		b.WriteString("  <tr><td colspan=\"4\">No AI calls this month.</td></tr>\n")
	}
	b.WriteString(`  </tbody></table></div>
  <a href="/admin">Back to administration</a>
</main>
</body>
</html>`)
	return b.String()
}
