package handlers

import (
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/export"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// BusinessSettingsPath is where owners set tax, pricing and the financial
// year (#1535).
const BusinessSettingsPath = "/settings/business"

const (
	settingsHistoryShown   = 20
	settingsHistorySummary = 100
)

// BusinessSettingsHandler serves Business settings:
//
//	GET  /settings/business              the settings and the form
//	POST /settings/business              step=preview, save, confirm or edit
//	POST /settings/business/preview      the example sales alone, while typing
//	POST /settings/business/access       let an admin or accountant change them (owners)
//	GET  /settings/business/summary      a page to print; ?download=1 saves it
//	GET  /settings/business/summary.csv  the same as a spreadsheet
//	GET, POST /settings/business/tax-categories  products taxed differently
//
// Every one is for an owner or an admin an owner has allowed, and an
// accountant may read them. The role and permission are read from the
// database on each request, and the repository checks again when it saves.
type BusinessSettingsHandler struct {
	renderer *render.Renderer
	finance  *services.FinanceService
	fallback *time.Location
}

func NewBusinessSettingsHandler(r *render.Renderer, f *services.FinanceService, fallback *time.Location) *BusinessSettingsHandler {
	return &BusinessSettingsHandler{renderer: r, finance: f, fallback: fallback}
}

func (h *BusinessSettingsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	acct, _ := AccountFrom(r.Context())
	// An accountant reads the page, its example and the downloads; saving
	// takes an owner's permission, as it does for an admin.
	reading := r.Method == http.MethodGet || r.Method == http.MethodHead || r.URL.Path == BusinessSettingsPath+"/preview"
	if !acct.CanChangeFinance() && !(reading && acct.CanSeeFinance()) {
		http.Error(w, "Only an owner, or an admin an owner has allowed, can open Business settings.", http.StatusForbidden)
		return
	}
	saved, err := h.finance.Get(r.Context(), acct.Workspace.ID)
	if err != nil {
		log.Println("❌ business settings:", err)
		http.Error(w, "Business settings are unavailable right now. Please try again.", http.StatusServiceUnavailable)
		return
	}
	p := &settingsPage{h: h, r: r, acct: acct, saved: saved, form: services.InputFrom(saved)}
	switch r.URL.Path {
	case TaxCategoriesPath:
		p.categories(w)
	case BusinessSettingsPath + "/preview":
		p.preview(w)
	case BusinessSettingsPath + "/access":
		p.access(w)
	case BusinessSettingsPath + "/summary":
		p.summary(w)
	case BusinessSettingsPath + "/summary.csv":
		p.summaryCSV(w)
	default:
		if r.Method == http.MethodPost {
			p.post(w)
			return
		}
		p.show(w)
	}
}

// settingsPage is one request: what is saved, and what the form holds.
type settingsPage struct {
	h     *BusinessSettingsHandler
	r     *http.Request
	acct  domain.Account
	saved domain.FinanceSettings
	form  services.FinanceInput
	view  render.BusinessSettingsView
}

func (p *settingsPage) show(w http.ResponseWriter) {
	q := p.r.URL.Query()
	switch {
	case q.Get("saved") == "1":
		p.view.Notice = "Saved. New sales use these settings. Sales already made keep theirs."
	case q.Get("access") == "1":
		p.view.Notice = "Saved who can change these settings."
	case q.Get("moved") == "1":
		p.view.Problem = "Nothing was saved. Tax settings are now on this page. Please make the change here."
	}
	p.render(w, http.StatusOK, nil)
}

func (p *settingsPage) read() (domain.FinanceSettings, error) {
	v := p.r.PostFormValue
	p.form = services.FinanceInput{Registration: v("registration"), Name: v("name"), Number: v("number"), Rate: v("rate"),
		Inclusive: v("inclusive") == "1", NoTaxReduces: v("no_tax") == "reduce", PurchaseTax: v("purchase_tax"),
		YearMonth: v("year_month"), YearDay: v("year_day"), Version: v("version")}
	return services.ApplyFinanceInput(p.saved, p.form)
}

func (p *settingsPage) post(w http.ResponseWriter) {
	next, err := p.read()
	p.view.Open = true
	step := p.r.PostFormValue("step")
	var problems services.ValidationErrors
	if errors.As(err, &problems) {
		p.view.Problem = "Nothing was saved. Fix the highlighted fields."
		p.render(w, http.StatusUnprocessableEntity, problems)
		return
	}
	if next.Version != p.saved.Version && len(next.Changes(p.saved)) > 0 {
		p.stale(w)
		return
	}
	switch step {
	case "save", "confirm":
		// A change to what customers pay, or to what goes in the books for
		// purchases, is shown first and needs a second, deliberate press.
		sales := !next.SaleTax.SameCharges(p.saved.SaleTax)
		if step == "save" && (sales || next.PurchaseTax != p.saved.PurchaseTax) {
			if p.view.AskingSales = sales; sales {
				p.view.Asking = p.moneyChanges(next)
			}
			for _, f := range next.ChangeFindings(p.saved) {
				p.view.Asking = append(p.view.Asking, f.Text)
			}
			p.render(w, http.StatusOK, nil)
			return
		}
		err := p.h.finance.Save(p.r.Context(), p.acct.Workspace.ID, p.acct.User.ID, next)
		switch {
		case errors.Is(err, repository.ErrFinanceStale):
			p.stale(w)
		case errors.Is(err, repository.ErrNotFound):
			http.Error(w, "You can't change these settings any more. Nothing was saved. Ask an owner.", http.StatusForbidden)
		case err != nil:
			log.Println("❌ save business settings:", err)
			http.Error(w, "The settings could not be saved. Please try again.", http.StatusInternalServerError)
		default:
			http.Redirect(w, p.r, BusinessSettingsPath+"?saved=1", http.StatusSeeOther)
		}
	default: // preview, or back from the question
		p.render(w, http.StatusOK, nil)
	}
}

// stale answers a page that was opened before someone else's change: what is
// saved now is shown, and nothing typed is kept over it.
func (p *settingsPage) stale(w http.ResponseWriter) {
	if now, err := p.h.finance.Get(p.r.Context(), p.acct.Workspace.ID); err == nil {
		p.saved = now
	}
	p.form = services.InputFrom(p.saved)
	p.view.Problem = "Nothing was saved. Someone changed these settings after you opened the page. This is how they are now; make your change again if you still want it."
	p.render(w, http.StatusConflict, nil)
}

// preview answers the page's script with the example sales for what is typed.
func (p *settingsPage) preview(w http.ResponseWriter) {
	next, err := p.read()
	var problems services.ValidationErrors
	if errors.As(err, &problems) && problems["rate"] != "" {
		p.view.ExampleError = problems["rate"]
	} else {
		p.examples(next)
	}
	p.h.renderer.OK(w, "finance_examples", &render.RenderData{Account: accountBar(p.acct), BusinessSettings: p.view})
}

func (p *settingsPage) access(w http.ResponseWriter) {
	id, err := strconv.Atoi(p.r.PostFormValue("user"))
	if err == nil {
		err = p.h.finance.SetAccess(p.r.Context(), p.acct.Workspace.ID, p.acct.User.ID, id, p.r.PostFormValue("allow") == "1")
	} else {
		err = repository.ErrNotFound
	}
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.Error(w, "Only an owner can choose who changes these settings, and only for an admin or accountant of this business.", http.StatusForbidden)
	case err != nil:
		log.Println("❌ business settings access:", err)
		http.Error(w, "That could not be saved. Please try again.", http.StatusInternalServerError)
	default:
		http.Redirect(w, p.r, BusinessSettingsPath+"?access=1#people", http.StatusSeeOther)
	}
}

func (p *settingsPage) render(w http.ResponseWriter, status int, errs map[string]string) {
	v, s, in := &p.view, p.saved, p.form
	p.describe(settingsHistoryShown)
	v.Registration, v.Name, v.Number, v.Rate = in.Registration, in.Name, in.Number, in.Rate
	v.Inclusive, v.NoTaxReduces = in.Inclusive, in.NoTaxReduces
	if in.PurchaseTax != "" {
		v.PurchaseTax = in.PurchaseTax
	}
	v.YearMonth, v.YearDay, v.Version = in.YearMonth, in.YearDay, in.Version
	for m := time.January; m <= time.December; m++ {
		n := strconv.Itoa(int(m))
		v.Months = append(v.Months, render.SettingChoice{Value: n, Label: m.String(), On: n == in.YearMonth})
	}
	v.Usual = currency.TaxFor(s.Country, "", "")
	v.Country = s.Country
	if c, ok := currency.LookupCountry(s.Country); ok {
		v.Country, v.RateNote, v.YearNote, v.PurchaseTaxNote = c.Name, c.RateNote, c.YearNote, c.PurchaseTaxNote
		if c.YearMonth != 1 || c.YearDay != 1 {
			v.SuggestedMonth, v.SuggestedDay = c.YearMonth, c.YearDay
			v.SuggestedYear = domain.FinanceSettings{YearMonth: c.YearMonth, YearDay: c.YearDay}.YearStart()
		}
	}
	if v.Usual.SuggestedRate > 0 {
		v.Suggested = domain.FormatRate(v.Usual.SuggestedRate)
	}
	if next, _ := services.ApplyFinanceInput(s, in); errs["rate"] != "" {
		v.ExampleError = errs["rate"]
	} else {
		p.examples(next)
	}

	v.Owner, v.ReadOnly = p.acct.Role == domain.RoleOwner, !p.acct.CanChangeFinance()
	v.TaxForms = v.Owner && taxFormsEnabled()
	if v.Owner {
		v.TimeZoneURL = "/data#business-zone"
		admins, err := p.h.finance.Admins(p.r.Context(), p.acct.Workspace.ID)
		if err != nil {
			log.Println("❌ business settings admins:", err)
		}
		for _, a := range admins {
			label := a.Email
			if a.FullName != "" {
				label = a.FullName + " (" + a.Email + ")"
			}
			if a.Role == domain.RoleAccountant {
				label += ", accountant"
			}
			v.Admins = append(v.Admins, render.SettingChoice{Value: strconv.Itoa(a.UserID), Label: label, On: a.Finance})
		}
	}
	today := time.Now().In(config.BusinessLocation(p.r.Context(), p.h.fallback))
	from, _ := s.YearOf(today)
	v.YearURL = "/executive?" + url.Values{"from": {from.Format(time.DateOnly)}, "to": {today.Format(time.DateOnly)}}.Encode()

	p.h.renderer.RenderStatus(w, status, "business_settings", &render.RenderData{Title: "Business settings",
		Description: "Tax, pricing and your financial year", Page: "business_settings", Errors: errs,
		Account: accountBar(p.acct), BusinessSettings: *v})
}

// describe fills in what is saved, in words: for the page and the summary.
func (p *settingsPage) describe(history int) {
	v, s := &p.view, p.saved
	loc := config.BusinessLocation(p.r.Context(), p.h.fallback)
	v.Business, v.Findings, v.PurchaseTax = p.acct.Workspace.Name, s.Findings(), s.PurchaseTax
	if s.ConfirmedAt != nil {
		v.Confirmed = settingsTime(*s.ConfirmedAt, loc) + " by " + s.ConfirmedBy
	}
	tax := s.Tax()
	rate := "None charged"
	if s.Rate > 0 {
		rate = domain.FormatRate(s.Rate) + "%, " + map[bool]string{true: "already in your prices", false: "added to your prices"}[s.Inclusive]
	}
	number := s.Number
	if number == "" {
		number = "None entered"
	}
	country := s.Country
	if c, ok := currency.LookupCountry(s.Country); ok {
		country = c.Name
	}
	cur := currency.For(s.Currency)
	v.Facts = []render.Fact{
		{Label: tax.Label(), Value: rate},
		{Label: "Registered for " + tax.Inline(), Value: settingWords(domain.FieldRegistration, s.Registration)},
		{Label: tax.NumberLabel, Value: number},
	}
	if s.Rate > 0 && s.Inclusive {
		v.Facts = append(v.Facts, render.Fact{Label: "A sale with no " + tax.Inline(),
			Value: settingWords(domain.FieldNoTaxPrice, map[bool]string{true: "reduce", false: "keep"}[s.NoTaxReduces])})
	}
	if s.PurchaseTax != domain.PurchaseTaxUnset {
		v.Facts = append(v.Facts, render.Fact{Label: settingLabel(domain.FieldPurchaseTax, tax), Value: settingWords(domain.FieldPurchaseTax, s.PurchaseTax)})
	}
	v.Facts = append(v.Facts,
		render.Fact{Label: "Financial year starts", Value: s.YearStart()},
		render.Fact{Label: "Country and currency", Value: country + ", " + cur.Name + " (" + cur.Code + ")"},
		render.Fact{Label: "Time zone", Value: loc.String()})
	categories, err := p.h.finance.TaxCategories(p.r.Context(), p.acct.Workspace.ID)
	if err != nil {
		log.Println("❌ business settings tax categories:", err)
	}
	for _, c := range categories {
		if c.Active {
			v.Facts = append(v.Facts, render.Fact{Label: "Tax category: " + c.Name, Value: c.Tax().Treatment() + ", " + countOf(c.Products, "product")})
		}
	}
	changes, err := p.h.finance.History(p.r.Context(), p.acct.Workspace.ID, history)
	if err != nil {
		log.Println("❌ business settings history:", err)
	}
	for _, c := range changes {
		if c.Field == domain.FieldTaxRate && c.Old == c.New {
			// The first answer to the tax question on New sale (#1618).
			v.History = append(v.History, render.FinanceHistoryRow{At: settingsTime(c.At, loc), Who: c.Actor + " (" + c.Role + ")",
				What: "Said no " + tax.Inline() + " is charged", New: settingWords(c.Field, c.New)})
			continue
		}
		v.History = append(v.History, render.FinanceHistoryRow{At: settingsTime(c.At, loc), Who: c.Actor + " (" + c.Role + ")",
			What: settingLabel(c.Field, tax), Old: settingWords(c.Field, c.Old), New: settingWords(c.Field, c.New)})
	}
}

func settingsTime(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("Jan 2, 2006, 3:04 PM")
}

// settingLabel names a field of the history.
func settingLabel(field string, tax currency.Tax) string {
	switch field {
	case domain.FieldTaxName:
		return "Tax name"
	case domain.FieldTaxNumber:
		return tax.NumberLabel
	case domain.FieldTaxRate:
		return tax.Label() + " rate"
	case domain.FieldInclusive:
		return "Prices include " + tax.Inline()
	case domain.FieldNoTaxPrice:
		return "A sale with no " + tax.Inline()
	case domain.FieldRegistration:
		return "Registered for " + tax.Inline()
	case domain.FieldPurchaseTax:
		return tax.Label() + " on purchases"
	case domain.FieldYearStart:
		return "Financial year starts"
	case domain.FieldAllowedAdmin:
		return "Can change these settings"
	case domain.FieldTaxCategory:
		return "Tax category"
	case domain.FieldConfirmed:
		return "Settings confirmed, no change"
	case domain.FieldCountry:
		return "Country"
	}
	return strings.ReplaceAll(field, "_", " ")
}

// settingWords writes a stored value of the history for people.
func settingWords(field, value string) string {
	switch {
	case field == domain.FieldTaxRate && value != "":
		return value + "%"
	case field == domain.FieldYearStart:
		if t, err := time.Parse("01-02", value); err == nil {
			return t.Format("January 2")
		}
	case field == domain.FieldCountry:
		if c, ok := currency.LookupCountry(value); ok {
			return c.Name
		}
	case field == domain.FieldTaxName && value == "":
		return "the usual name"
	case (field == domain.FieldTaxNumber || field == domain.FieldTaxCategory) && value == "":
		return "none"
	}
	if words, ok := map[string]string{
		domain.FieldRegistration + domain.RegistrationUnset:     "Not stated",
		domain.FieldRegistration + domain.Registered:            "Yes",
		domain.FieldRegistration + domain.NotRegistered:         "No",
		domain.FieldPurchaseTax + domain.PurchaseTaxUnset:       "Not recorded separately",
		domain.FieldPurchaseTax + domain.PurchaseTaxRecoverable: "Claimed back, not a cost",
		domain.FieldPurchaseTax + domain.PurchaseTaxInCost:      "Not claimed back, part of the cost",
		domain.FieldNoTaxPrice + "keep":                         "Keeps the same price",
		domain.FieldNoTaxPrice + "reduce":                       "Costs less by the tax inside the price",
	}[field+value]; ok {
		return words
	}
	return value
}

var exampleLabels = map[string]string{"plain": "One item", "discount": "With 10% off"}

// examples prices the example sales under next with the code that prices
// real ones, beside what the customer pays now.
func (p *settingsPage) examples(next domain.FinanceSettings) {
	v, money, tax := &p.view, currency.For(p.saved.Currency).Cents, next.Tax()
	v.ExamplePrice, v.ExampleTax = money(domain.ExampleCents), tax.Label()
	now := examplesByKind(p.saved.SaleTax)
	for _, e := range domain.SaleExamples(next.SaleTax) {
		label := exampleLabels[e.Kind]
		if label == "" {
			label = "With no " + tax.Inline()
		}
		row := render.ExampleRow{Label: label, Pays: money(e.Totals.Total), Tax: money(e.Totals.Tax), Keep: money(e.Totals.Total - e.Totals.Tax)}
		if was := now[e.Kind].Total; was != e.Totals.Total {
			row.Was = money(was)
		}
		v.Examples = append(v.Examples, row)
	}
}

// examplesByKind is the examples to compare with. Where no tax is charged, a
// sale without tax is just a sale.
func examplesByKind(t domain.SaleTax) map[string]domain.SaleTotals {
	out := map[string]domain.SaleTotals{}
	for _, e := range domain.SaleExamples(t) {
		out[e.Kind] = e.Totals
	}
	if _, ok := out["no_tax"]; !ok {
		out["no_tax"] = out["plain"]
	}
	return out
}

// moneyChanges says what next does to a sale, in the owner's terms.
func (p *settingsPage) moneyChanges(next domain.FinanceSettings) []string {
	money, inline := currency.For(p.saved.Currency).Cents, next.Tax().Inline()
	item := "For an item priced " + money(domain.ExampleCents) + ", "
	was, now := examplesByKind(p.saved.SaleTax), examplesByKind(next.SaleTax)
	var out []string
	a, b := was["plain"], now["plain"]
	switch {
	case a.Total != b.Total:
		out = append(out, fmt.Sprintf("%scustomers will pay %s instead of %s.", item, money(b.Total), money(a.Total)))
	case a.Tax != b.Tax:
		before, after := money(a.Tax), money(b.Tax)
		if a.Tax == 0 {
			before = "none"
		}
		if b.Tax == 0 {
			after = "none"
		}
		out = append(out, fmt.Sprintf("%scustomers still pay %s, but %s of it is recorded as %s instead of %s.", item, money(b.Total), after, inline, before))
	}
	if a, b := was["no_tax"], now["no_tax"]; a.Total != b.Total {
		out = append(out, fmt.Sprintf("On a sale marked as having no %s, the same item will cost %s instead of %s.", inline, money(b.Total), money(a.Total)))
	}
	if len(out) == 0 { // a change too small to move the example
		out = append(out, fmt.Sprintf("The %s on new sales changes slightly.", inline))
	}
	return out
}

func (p *settingsPage) fileName(ext string) string {
	name := "business-settings"
	if slug := export.Slug(p.acct.Workspace.Name); slug != "" {
		name += "-" + slug
	}
	return name + "-" + time.Now().In(config.BusinessLocation(p.r.Context(), p.h.fallback)).Format(time.DateOnly) + ext
}

func (p *settingsPage) summary(w http.ResponseWriter) {
	p.describe(settingsHistorySummary)
	p.view.MadeOn = settingsTime(time.Now(), config.BusinessLocation(p.r.Context(), p.h.fallback))
	if p.r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", p.fileName(".html")))
	}
	p.h.renderer.OK(w, "business_settings_summary", &render.RenderData{Title: "Business settings", BusinessSettings: p.view})
}

func (p *settingsPage) summaryCSV(w http.ResponseWriter) {
	p.describe(settingsHistorySummary)
	v := p.view
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", p.fileName(".csv")))
	cw := csv.NewWriter(w)
	row := func(cells ...string) {
		for i, c := range cells {
			cells[i] = export.Cell(c)
		}
		cw.Write(cells)
	}
	row("Section", "Item", "Value", "Before", "Who", "When")
	row("Business", "Name", v.Business, "", "", "")
	for _, f := range v.Facts {
		row("Setting", f.Label, f.Value, "", "", "")
	}
	confirmed := v.Confirmed
	if confirmed == "" {
		confirmed = "Not confirmed"
	}
	row("Setting", "Confirmed", confirmed, "", "", "")
	for _, f := range v.Findings {
		row("To check", findingLabel(f.Severity), f.Text, "", "", "")
	}
	for _, c := range v.History {
		row("History", c.What, c.New, c.Old, c.Who, c.At)
	}
	cw.Flush()
}

func findingLabel(s domain.Severity) string {
	switch s {
	case domain.SeverityWarn:
		return "Check this"
	case domain.SeverityAccountant:
		return "Ask your accountant"
	}
	return "Note"
}
