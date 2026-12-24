package handlers

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"strings"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// PublicAssistantHandler serves the website helper (issue 595):
//
//	POST /assistant/ask   {"text": "..."}  → assistant.Result (kind "answer")
//
// It needs no sign-in, sees no business data and saves nothing. Questions
// are never stored or logged. Limits: per visitor per minute and per day,
// and a site-wide daily cap that bounds the Claude bill.
type PublicAssistantHandler struct {
	Visitor *assistant.Visitor
	// PerMinute and PerDay are keyed by the visitor's address; Sitewide
	// by one key for everyone. Any may be nil.
	PerMinute, PerDay, Sitewide *RateLimiter
}

const maxQuestionBody = 4*assistant.MaxQuestionRunes + 256

func (h *PublicAssistantHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeAssistant(w, http.StatusMethodNotAllowed, assistant.Result{Kind: assistant.KindError, Message: "Use POST."})
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeAssistant(w, http.StatusUnsupportedMediaType, assistant.Result{Kind: assistant.KindError, Message: "Send the question as JSON."})
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxQuestionBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || dec.More() {
		writeAssistant(w, http.StatusBadRequest, assistant.Result{Kind: assistant.KindError, Message: "That question was not readable. Try again."})
		return
	}
	// Count only questions that will reach the model.
	if strings.TrimSpace(body.Text) != "" {
		ip := clientIP(r)
		if (h.PerMinute != nil && !h.PerMinute.Allow(ip)) || (h.PerDay != nil && !h.PerDay.Allow(ip)) {
			w.Header().Set("Retry-After", "60")
			writeAssistant(w, http.StatusTooManyRequests, assistant.Result{Kind: assistant.KindError, Retry: true,
				Message: "That's a lot of questions. Wait a little, or read the Help page.", Links: helpLink(h.Visitor)})
			return
		}
		if h.Sitewide != nil && !h.Sitewide.Allow("all") {
			writeAssistant(w, http.StatusServiceUnavailable, assistant.Result{Kind: assistant.KindError,
				Message: "The helper is resting for today. The Help page answers most questions.", Links: helpLink(h.Visitor)})
			return
		}
	}
	allowSlowModel(w, h.Visitor.Timeout)
	writeAssistant(w, http.StatusOK, h.Visitor.Ask(r.Context(), body.Text))
}

func helpLink(v *assistant.Visitor) []assistant.Link {
	if label, ok := v.Pages["/help"]; ok {
		return []assistant.Link{{Label: label, Href: "/help"}}
	}
	return nil
}

// PublicPages are the pages the helper may link to, with their labels.
func PublicPages() map[string]string {
	pages := map[string]string{
		"/":                               "Home",
		"/#start":                         "Sign up",
		"/#pricing":                       "Pricing",
		"/help":                           "Help",
		"/for":                            "Who it's for",
		"/demo":                           "Try a sample sale",
		"/connect":                        "AumKeeper Connect",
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
		line("%s", domain.OfferCopyNote())
		line("Plans are chosen under Billing after sign-up. Do not describe or offer on-site or remote support: Specialist is not available yet.")
		for _, p := range domain.Plans {
			if p.Tier == domain.TierSpecialist {
				continue
			}
			// As the public pricing cards list it: without the remote support
			// line, which public pages must not offer (#731, #1292).
			line("%s plan: %s %s", p.Name, p.Summary, strings.Join(domain.PublicPlanIncludes(p), "; "))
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
