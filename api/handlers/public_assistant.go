package handlers

import (
	"fmt"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// The public fact sheet (issue 595): what Ask Aum may say about AumKeeper,
// and the pages it may point to. Used by assistant.FactGuide.

// PublicPages are the pages the helper may link to, with their labels.
func PublicPages() map[string]string {
	pages := map[string]string{
		"/":                               "Home",
		"/#start":                         "Sign up",
		"/#pricing":                       "Pricing",
		"/help":                           "Help",
		"/for":                            "Who it's for",
		"/demo":                           "Try a sample sale",
		"/tools/business-plan-generator":  "Business plan generator",
		"/tools/profit-margin-calculator": "Profit margin calculator",
	}
	for _, s := range FeatureSlugs {
		if p, ok := FeaturePage(s); ok {
			pages["/features/"+s] = p.Name
		}
	}
	for _, s := range IndustrySlugs {
		if p, ok := IndustryPage(s); ok {
			pages["/for/"+s] = p.Name
		}
	}
	return pages
}

// PublicFacts is everything the helper may say, built from the same data
// as the public pages so the two can't drift apart. supportEmail may be "".
func PublicFacts(supportEmail string) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	line("ABOUT")
	line("AumKeeper (Asset Under Management Keeper) is a business operating system for independent business owners. It connects everyday sales, inventory, invoices, customers and team workflows in one place.")
	line("It runs in the browser on phones, tablets and computers, with nothing to install; it can be added to the home screen.")
	line("Also included: a dashboard with today's sales, who is clocked in and what needs attention; team roles for owners, admins and members; in-app feedback to the AumKeeper team; an online storefront where customers order for pickup and pay when they pick up; staff sign-in on shared tablets and registers with a 4-digit PIN.")
	line("Sign-in uses one-time email links (no password). Each business's data is kept separate. The staff form omits Social Security numbers. Staff see their own scorecards; only owners and admins see team-wide scores.")
	line("Stock updates with every order, a cancelled order puts it back, and the dashboard warns when something runs low.")
	line("Owners can export their records and delete the business from Your Data.")
	line("")

	line("PRICE")
	if domain.EarlyAccess {
		line("AumKeeper is free during early access: every feature, no card, nothing to pay. Visitors sign up with their email. AumKeeper will email before any pricing starts, and nobody is charged unless they choose a plan.")
	} else {
		line("New businesses get a free month with every feature, no card needed. One payment covers the first 12 months of Standard: $69 if ordered within a week of signing up, or $169 after that. From the second year Standard is $69 a month. Payment is by card online or in person; plans are chosen under Billing after sign-up.")
		for _, p := range domain.Plans {
			line("%s plan: %s %s", p.Name, p.Summary, strings.Join(p.Includes, "; "))
		}
	}
	line("")

	for _, s := range FeatureSlugs {
		p, ok := FeaturePage(s)
		if !ok {
			continue
		}
		line("FEATURE: %s (page /features/%s)", p.Name, s)
		line("%s", p.Lead)
		for _, pts := range [][]render.FeaturePoint{p.Benefits, p.Details, p.FAQ} {
			for _, pt := range pts {
				line("- %s: %s", pt.Title, pt.Body)
			}
		}
		line("")
	}
	line("WHO IT'S FOR (pages under /for)")
	for _, s := range IndustrySlugs {
		if p, ok := IndustryPage(s); ok {
			line("- %s (/for/%s): %s", p.Name, s, p.Lead)
		}
	}
	line("")
	line("FREE TOOLS (no account needed)")
	line("- Profit margin calculator (/tools/profit-margin-calculator): margin, markup and gross profit.")
	line("- Business plan generator (/tools/business-plan-generator): startup costs, monthly profit and 12-month cash flow.")
	line("- Sample sale (/demo): try a sale without signing up.")
	line("")
	line("HELP")
	if supportEmail != "" {
		line("The Help page (/help) answers common questions. Support email: %s.", supportEmail)
	} else {
		line("The Help page (/help) answers common questions.")
	}
	return b.String()
}
