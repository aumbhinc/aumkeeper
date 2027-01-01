package handlers

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// NewAdminProspectPackageHandler serves the onboarding package for one
// unclaimed prospect (#1107, Operation Aum Delivery Phase III):
//
//	GET /admin/prospects/{id}/package
//
// It gathers what an owner needs to decide, for staff to review before
// anything is sent: the business profile, the private demonstration and
// its readiness, pricing from the catalog, an estimate only from figures
// the owner gave, the onboarding steps and the claim email as a draft.
//
// The page reads only. It sends no email, invites nobody, publishes
// nothing and saves nothing (the owner's figure lives in the URL only).
// Only ADMIN_EMAILS get in, and only for a business that is still
// unclaimed; everything else is 404.
func NewAdminProspectPackageHandler(pool *pgxpool.Pool, isAdmin func(email string) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		acct, ok := AccountFrom(r.Context())
		if !ok || isAdmin == nil || pool == nil || !isAdmin(acct.User.Email) || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		id, _ := strconv.Atoi(r.PathValue("id"))
		if id <= 0 {
			http.NotFound(w, r)
			return
		}
		unclaimed, _, err := repository.ProspectAccess(r.Context(), pool, id)
		if errors.Is(err, repository.ErrNotProspect) || (err == nil && !unclaimed) {
			// A claimed business belongs to its owner: support access
			// granted by the owner does not open a sales package.
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			return
		}
		p, hours, items, err := repository.ProspectForEdit(r.Context(), pool, id)
		if errors.Is(err, repository.ErrNotProspect) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			return
		}
		pkg := buildProspectPackage(p, len(hours) > 0, items, r.URL.Query().Get("hourly"))
		pkg.HoursLines = pickupHoursLines(hours)
		prospectPage(w, prospectPackageTmpl, pkg)
	})
}

type packagePlan struct {
	Name, Price, Summary string
	Includes             []string
	Note                 string
}

type packageCheck struct {
	Label string
	Done  bool
	Fix   string
}

type prospectPackage struct {
	P                       repository.ProspectPreview
	HoursLines              []string
	ItemCount, WithRefPrice int
	Ready                   []packageCheck
	Plans                   []packagePlan
	Hourly                  string // the owner's figure as entered, echoed back
	HourlyError             bool
	Estimate                *packageEstimate
	EmailSubject, EmailBody string
	ClaimDays               int
	Restricted              bool // sells age-restricted products
}

// packageEstimate is the only figure the package derives. It uses the
// owner's own value of an hour and the catalog's Intelligent price, and
// says both.
type packageEstimate struct {
	HoursPerMonth string // break-even hours a month, one decimal, rounded up
	Basis         string
}

func buildProspectPackage(p repository.ProspectPreview, hasHours bool, items []repository.ProspectEditItem, hourly string) prospectPackage {
	pkg := prospectPackage{P: p, ItemCount: len(items), ClaimDays: int(services.OwnerClaimTTL.Hours() / 24)}
	for _, it := range items {
		if it.HistoricalPriceCents != nil {
			pkg.WithRefPrice++
		}
	}
	pkg.Ready = []packageCheck{
		{Label: "Business name and pickup address", Done: p.Name != "" && p.Address != "", Fix: "Edit the business"},
		{Label: "Phone number", Done: p.Phone != "", Fix: "Edit the business"},
		{Label: "Opening hours", Done: hasHours, Fix: "Edit the business"},
		{Label: "Items loaded", Done: len(items) > 0, Fix: "Add or import items"},
		// Selling prices are only ever set by the owner after claiming.
		{Label: "Selling prices confirmed by the owner", Done: false, Fix: "The owner sets them after claiming, on Review your business"},
	}
	if restrictedCategory(p.Category) {
		pkg.Restricted = true
		pkg.Ready = append(pkg.Ready, packageCheck{
			Label: "Compliance check for age-restricted products (tobacco, vape or alcohol)",
			Done:  false,
			Fix:   "Founder decision: online checkout for these stays off until it is verified",
		})
	}
	for _, plan := range domain.Catalog() {
		pp := packagePlan{Name: plan.Name, Summary: plan.Summary, Includes: plan.Includes}
		switch {
		case !plan.Available():
			// Same as the public pages: a plan that is coming soon shows no price.
			pp.Price = "Coming soon"
		case plan.Rate.UnitCents == 0:
			// Same wording as the public pricing cards.
			pp.Price = domain.PublicPlanPrice(plan)
		case plan.PerLocation:
			pp.Price = fmt.Sprintf("%s a %s per location", currency.PlatformFor("").Plain(int64(plan.Rate.UnitCents)), plan.Rate.Interval)
		default:
			pp.Price = fmt.Sprintf("%s a %s", currency.PlatformFor("").Plain(int64(plan.Rate.UnitCents)), plan.Rate.Interval)
		}
		if plan.Key != domain.PlanFree && plan.Available() && domain.EarlyAccess {
			pp.Note = "Not orderable while early access is on."
		}
		pkg.Plans = append(pkg.Plans, pp)
	}
	pkg.Hourly = strings.TrimSpace(hourly)
	if pkg.Hourly != "" {
		cents, ok := parseHourlyCents(pkg.Hourly)
		if !ok {
			pkg.HourlyError = true
		} else {
			pkg.Estimate = intelligentBreakEven(cents)
		}
	}
	pkg.EmailSubject, pkg.EmailBody = services.OwnerClaimEmail("[one-time link, created only when the claim email is sent]")
	return pkg
}

// restrictedCategory reports whether a business category names
// age-restricted products, whose online checkout stays off until
// compliance is verified.
func restrictedCategory(category string) bool {
	for _, w := range strings.FieldsFunc(strings.ToLower(category), func(r rune) bool { return r < 'a' || r > 'z' }) {
		switch w {
		case "smoke", "vape", "vapor", "tobacco", "cigar", "cigars", "hookah", "kratom", "cbd", "wine", "wines", "beer", "beers", "liquor", "alcohol", "bar", "pub", "brewery", "spirits":
			return true
		}
	}
	return false
}

// parseHourlyCents reads a dollar amount such as "25" or "22.50" into
// cents. It accepts $1.00 to $1,000.00 an hour and nothing else.
func parseHourlyCents(v string) (int64, bool) {
	v = strings.TrimPrefix(strings.ReplaceAll(v, ",", ""), "$")
	whole, frac, hasFrac := strings.Cut(v, ".")
	if whole == "" || len(whole) > 4 || (hasFrac && (len(frac) == 0 || len(frac) > 2)) {
		return 0, false
	}
	for _, c := range whole + frac {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	d, _ := strconv.ParseInt(whole, 10, 64)
	cents := d * 100
	if hasFrac {
		f, _ := strconv.ParseInt(frac, 10, 64)
		if len(frac) == 1 {
			f *= 10
		}
		cents += f
	}
	if cents < 100 || cents > 100000 {
		return 0, false
	}
	return cents, true
}

// intelligentBreakEven is how many hours a month Intelligent must save the
// owner to cover its price, in tenths of an hour, rounded up so it never
// understates. Integer arithmetic only.
func intelligentBreakEven(hourlyCents int64) *packageEstimate {
	var price int64
	for _, plan := range domain.Plans {
		if plan.Key == domain.PlanStandard {
			price = int64(plan.Rate.MonthlyCents(1))
		}
	}
	if price <= 0 || hourlyCents <= 0 {
		return nil
	}
	tenths := (price*10 + hourlyCents - 1) / hourlyCents
	return &packageEstimate{
		HoursPerMonth: fmt.Sprintf("%d.%d", tenths/10, tenths%10),
		Basis: fmt.Sprintf("Intelligent at %s a month (the catalog price) divided by %s an hour (the owner's own figure, entered here and not saved), rounded up to the next tenth of an hour.",
			currency.PlatformFor("").Plain(price), currency.PlatformFor("").Plain(hourlyCents)),
	}
}

var prospectPackageTmpl = template.Must(template.New("pkg").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex,nofollow"><title>Onboarding package</title>` + prospectStyle + `
<p class="note">Private, for AumKeeper staff. This page sends nothing, invites nobody and publishes nothing. <a href="/admin/prospects">Back</a> · <a href="/admin/prospects/{{.P.ID}}/edit">Edit</a></p>
<h1>Onboarding package: {{.P.Name}}</h1>

<h2>1. Business profile</h2>
<ul><li><strong>Address:</strong> {{.P.Address}}</li>
<li><strong>Phone:</strong> {{if .P.Phone}}{{.P.Phone}}{{else}}not set{{end}}</li>
<li><strong>Category:</strong> {{if .P.Category}}{{.P.Category}}{{else}}not set{{end}}</li>
<li><strong>Time zone:</strong> {{if .P.TimeZone}}{{.P.TimeZone}}{{else}}not set{{end}}</li>
{{if .Restricted}}<li><strong>Age-restricted products:</strong> this business sells them. They are not loaded here, and their online checkout stays off until compliance is verified.</li>{{end}}
<li><strong>Items:</strong> {{.ItemCount}}, of which {{.WithRefPrice}} have an unconfirmed historical price and none has a selling price yet</li></ul>
{{if .HoursLines}}<p><strong>Hours</strong></p><ul>{{range .HoursLines}}<li>{{.}}</li>{{end}}</ul>{{end}}

<h2>2. Private demonstration</h2>
<p><a href="/admin/prospects/{{.P.ID}}/preview">Open the private preview</a>. Staff only: not public, not indexed, ordering off.</p>
<ul>{{range .Ready}}<li>{{if .Done}}Done{{else}}Not yet{{end}}: {{.Label}}{{if not .Done}} <span class="note">({{.Fix}})</span>{{end}}</li>{{end}}</ul>

<h2>3. Pricing</h2>
<ul>{{range .Plans}}<li><strong>{{.Name}}: {{.Price}}.</strong> {{.Summary}}{{if .Note}} <span class="note">{{.Note}}</span>{{end}}</li>{{end}}</ul>

<h2>4. Estimated financial benefit</h2>
{{if .Estimate}}<p><strong>Estimate:</strong> Intelligent pays for itself if it saves the owner <strong>{{.Estimate.HoursPerMonth}} hours a month</strong>.</p>
<p class="note">Basis: {{.Estimate.Basis}} It is not a promise of savings and does not use any sales or cost data.</p>
{{else}}<p>Not estimated. AumKeeper shows no savings figure without the owner's own numbers.</p>{{end}}
{{if .HourlyError}}<p role="alert">Enter a dollar amount between 1 and 1,000, such as 25 or 22.50.</p>{{end}}
<form method="get" action="/admin/prospects/{{.P.ID}}/package">
<label>What the owner says an hour of their time is worth, in dollars<input name="hourly" inputmode="decimal" maxlength="9" value="{{.Hourly}}"></label>
<button>Show the break-even</button></form>

<h2>5. Onboarding steps for the owner</h2>
<ol><li>Open the one-time link in the claim email (it works once and expires in {{.ClaimDays}} days) and confirm. Everything prepared here is kept.</li>
<li>On <strong>Review your business</strong>, check the items and set a selling price on each item to sell.</li>
<li>Turn on pickup ordering with the explicit confirmation. Only priced items are published.</li>
<li>Optionally grant AumKeeper support limited, expiring access, and revoke it at any time.</li>
<li>Record the first sale.</li></ol>

<h2>6. Owner invitation draft</h2>
<p><strong>Not sent.</strong> Sending is the claim form on the Edit page, only after the founder authorizes contacting this owner at a verified address.</p>
<p><strong>Subject:</strong> {{.EmailSubject}}</p>
<pre style="white-space:pre-wrap;font:inherit">{{.EmailBody}}</pre>
</body></html>`))
