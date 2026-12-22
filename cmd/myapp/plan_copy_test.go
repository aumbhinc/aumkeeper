package main

import (
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// Customer-facing plan copy (#731). When early access ends, every page,
// the homepage included, must show the owner's canonical offer, built from
// the plan catalog (domain.OfferCopy), and nothing of the older offer.

// planCopySurfaces renders every public or signed-in surface that has an
// early-access-off branch, keyed by what it is.
func planCopySurfaces(t *testing.T) map[string]string {
	t.Helper()
	r := render.NewRenderer(loadTemplates(t), false)
	app := buildRoutes(r, nil)
	out := map[string]string{}
	paths := []string{"/", "/help", "/for", "/demo"}
	for _, s := range handlers.FeatureSlugs {
		paths = append(paths, "/features/"+s)
	}
	for _, s := range handlers.IndustrySlugs {
		paths = append(paths, "/for/"+s)
	}
	for _, p := range paths {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d", p, rec.Code)
		}
		out[p] = rec.Body.String()
	}
	page := func(name, tpl string, data *render.RenderData) {
		rec := httptest.NewRecorder()
		r.OK(rec, tpl, data)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", name, rec.Code)
		}
		out[name] = rec.Body.String()
	}
	bar := func(b render.AccountBar) *render.RenderData {
		b.WorkspaceName, b.Email = "Corner Market", "owner@example.test"
		return &render.RenderData{Account: b}
	}
	page("onboarding", "onboarding", &render.RenderData{Auth: render.AuthView{UserEmail: "owner@example.test"}})
	page("dashboard, plan ended", "dashboard", bar(render.AccountBar{PlanEnded: true, SaveBlocked: true}))
	page("dashboard, 2 days left", "dashboard", bar(render.AccountBar{TrialDaysLeft: 2}))
	page("dashboard, 20 days left", "dashboard", bar(render.AccountBar{TrialDaysLeft: 20}))
	out["public assistant facts"] = handlers.PublicFacts("help@example.test")
	return out
}

func TestEarlyAccessOffPagesCarryTheCanonicalOffer(t *testing.T) {
	defer func(v bool) { domain.EarlyAccess = v }(domain.EarlyAccess)
	domain.EarlyAccess = false
	pages := planCopySurfaces(t)

	gone := []string{"$169", "first year", "free trial", "start free trial", "paused until you subscribe"}
	priceForm := regexp.MustCompile(`\$[\d,.]+/(month|week)( per location)?`)
	typedAmount := regexp.MustCompile(`\$69\b|\$690\b`)
	allowed := map[string]bool{domain.IntelligentPrice(): true, domain.SpecialistPrice(): true}
	spec, _ := domain.PlanByKey(domain.PlanSpecialist)
	specialistRate := fmt.Sprintf("$%d/%s", spec.Rate.UnitCents/100, spec.Rate.Interval) // "$690/week"
	for name, body := range pages {
		lower := strings.ToLower(body)
		for _, g := range gone {
			if strings.Contains(lower, g) {
				t.Errorf("%s still says %q", name, g)
			}
		}
		// Amounts come only from the catalog: every "$X/month" or "$X/week"
		// is a catalog price, and no other $69 or $690 is typed.
		for _, m := range priceForm.FindAllString(body, -1) {
			if !allowed[m] {
				t.Errorf("%s shows %q, which is not a catalog price", name, m)
			}
		}
		// Specialist is charged per location: every statement of its weekly
		// rate says so (docs/commercial-playbook.md, #1299).
		if n := strings.Count(body, specialistRate); n != strings.Count(body, specialistRate+" per location") {
			t.Errorf("%s states Specialist's price %q without \"per location\"", name, specialistRate)
		}
		rest := strings.ReplaceAll(strings.ReplaceAll(body, domain.SpecialistPrice(), ""), domain.IntelligentPrice(), "")
		if m := typedAmount.FindString(rest); m != "" {
			t.Errorf("%s has %q outside the catalog values", name, m)
		}
	}

	has := func(name, want string) {
		t.Helper()
		if !strings.Contains(pages[name], template.HTMLEscapeString(want)) {
			t.Errorf("%s is missing %q", name, want)
		}
	}
	has("/help", domain.OfferCopyBrief())
	has("/help", domain.OfferCopyNote())
	// The homepage: the offer, one pricing card per catalog plan with its
	// catalog price, Specialist marked as not available, no remote support
	// line, and the same Start free button as every other page.
	has("/", domain.OfferCopyBrief())
	has("/", domain.SpecialistNotYet)
	for _, p := range domain.Catalog() {
		has("/", p.Name)
		has("/", domain.PublicPlanPrice(p))
	}
	if strings.Contains(pages["/"], template.HTMLEscapeString(domain.RemoteSupportLine)) {
		t.Error("the homepage offers remote professional support, which is not available")
	}
	if !strings.Contains(pages["/"], ">Start free<") {
		t.Error("the homepage is missing the Start free button")
	}
	has("public assistant facts", domain.OfferCopyNote())
	has("onboarding", domain.OfferCopyBrief())
	has("dashboard, plan ended", domain.OfferPromise)
	has("dashboard, 2 days left", domain.OfferAfter())
	has("dashboard, 2 days left", "Intelligent included: 2 days left.")
	has("dashboard, 20 days left", "Intelligent included: 20 days left.")
	for _, s := range handlers.FeatureSlugs {
		has("/features/"+s, domain.OfferCopyBrief())
	}
	for _, s := range handlers.IndustrySlugs {
		has("/for/"+s, domain.OfferCopyNote())
		has("/for/"+s, domain.OfferCopyBrief())
	}
	for _, name := range []string{"/for", "/demo"} {
		if !strings.Contains(pages[name], ">Start free<") {
			t.Errorf("%s is missing the Start free button", name)
		}
	}
	// The canonical sentence, word for word.
	want := "Free forever. The first month of Intelligent is included for new eligible customers. " +
		"After that, continue on Free or choose Intelligent at $69/month. Specialist is $690/week per location. " +
		"No automatic charges and no credit card required. Your business data and manual functions stay."
	if got := domain.OfferCopy(); got != want {
		t.Errorf("OfferCopy() = %q, want %q", got, want)
	}
	// Specialist is never offered as available.
	if !strings.Contains(pages["/help"], domain.SpecialistNotYet) {
		t.Error("help does not mark Specialist as not available yet")
	}
}

// Change the catalog price and every page follows: nothing is typed in a
// template or a handler.
func TestOfferCopyFollowsTheCatalog(t *testing.T) {
	defer func(v bool) { domain.EarlyAccess = v }(domain.EarlyAccess)
	domain.EarlyAccess = false
	saved := append([]domain.PlanOption(nil), domain.Plans...)
	defer func() { domain.Plans = saved }()
	plans := append([]domain.PlanOption(nil), saved...)
	for i := range plans {
		switch plans[i].Key {
		case domain.PlanStandard:
			plans[i].Rate.UnitCents = 7900
		case domain.PlanSpecialist:
			plans[i].Rate.UnitCents = 79000
		}
	}
	domain.Plans = plans

	for name, body := range planCopySurfaces(t) {
		for _, old := range []string{"$69/month", "$690/week"} {
			if strings.Contains(body, old) {
				t.Errorf("%s still shows %q after the catalog changed", name, old)
			}
		}
	}
	if got := domain.OfferAfter(); !strings.Contains(got, "$79/month") {
		t.Errorf("OfferAfter() = %q", got)
	}
}

// With early access on, customers see what they saw before: the early
// access wording stays, and the new offer does not appear.
func TestEarlyAccessOnPagesKeepTheirWording(t *testing.T) {
	defer func(v bool) { domain.EarlyAccess = v }(domain.EarlyAccess)
	domain.EarlyAccess = true
	pages := planCopySurfaces(t)

	for name, wants := range map[string][]string{
		"/help":                   {"What is early access?", "Every feature is unlocked and no card is needed. We&#39;ll email you before any pricing starts.", "Nothing during early access. You won&#39;t be charged unless you choose a plan."},
		"/for/convenience-stores": {"AumKeeper is free during early access, with every feature included.", "Free during early access, every feature, no card needed. We email you a sign-in link, so there's no password."},
		"/features/orders":        {"Get free early access", "Free during early access, every feature"},
		"/":                       {"Get free early access", "Free during early access."},
		"/for":                    {"Get free early access"},
		"/demo":                   {"Start my business workspace"},
		"onboarding":              {"You have free early access: every feature, no card needed."},
		"public assistant facts":  {"AumKeeper is free during early access: every feature, no card, nothing to pay."},
	} {
		for _, w := range wants {
			if !strings.Contains(pages[name], w) {
				t.Errorf("early access: %s is missing %q", name, w)
			}
		}
	}
	for name, body := range pages {
		// The dashboard banners are filled in by hand here; the handler
		// never sets them while early access is on.
		if strings.HasPrefix(name, "dashboard") {
			continue
		}
		for _, g := range []string{domain.OfferIncluded, "Intelligent included:", "Start free<", "Your included month of Intelligent"} {
			if strings.Contains(body, g) {
				t.Errorf("early access: %s shows the early-access-off wording %q", name, g)
			}
		}
	}
}
