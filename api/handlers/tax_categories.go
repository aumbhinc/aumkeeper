package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// TaxCategoriesPath is where the owner sets up products taxed differently
// from the standard rate (#1536). It is part of Business settings: the same
// people may open it, and changes join the same history.
const TaxCategoriesPath = BusinessSettingsPath + "/tax-categories"

// TaxCategoryLister reads a business's tax categories.
type TaxCategoryLister func(ctx context.Context, workspaceID int) ([]domain.TaxCategory, error)

// categories serves the page: GET, and POST with step=save (add or change),
// confirm (after being shown what a change does), retire and restore.
func (p *settingsPage) categories(w http.ResponseWriter) {
	list, err := p.h.finance.TaxCategories(p.r.Context(), p.acct.Workspace.ID)
	if err != nil {
		log.Println("❌ tax categories:", err)
		http.Error(w, "Tax categories are unavailable right now. Please try again.", http.StatusServiceUnavailable)
		return
	}
	v := &render.TaxCategoriesView{Standard: domain.FormatRate(p.saved.Rate) + "%"}
	if p.saved.Rate <= 0 {
		v.Standard = ""
	}
	if p.r.Method != http.MethodPost {
		if p.r.URL.Query().Get("saved") == "1" {
			v.Notice = "Saved. New sales use it. Sales already made keep the tax they had."
		}
		p.showCategories(w, http.StatusOK, v, list, nil)
		return
	}

	f := p.r.PostFormValue
	id, _ := strconv.Atoi(f("id"))
	var was domain.TaxCategory
	for _, c := range list {
		if c.ID == id && id != 0 {
			was = c
		}
	}
	if id != 0 && was.ID == 0 {
		http.NotFound(w, p.r)
		return
	}
	next, step := was, f("step")
	switch step {
	case "retire", "restore":
		next.Active = step == "restore"
	case "save", "confirm":
		next, err = services.ParseTaxCategory(id, f("name"), f("kind"), f("rate"))
		if id != 0 {
			next.Active = was.Active
		}
		v.Form = render.TaxCategoryForm{ID: id, Name: f("name"), Kind: f("kind"), Rate: f("rate"), Was: f("was")}
		var problems services.ValidationErrors
		if errors.As(err, &problems) {
			v.Problem = "Nothing was saved. Fix the highlighted fields."
			p.showCategories(w, http.StatusUnprocessableEntity, v, list, problems)
			return
		}
		// Changing what products in use are charged is shown first and needs
		// a second, deliberate press, as on Business settings.
		if step == "save" && was.Products > 0 && was.Tax().Code() != next.Tax().Code() && was.String() == f("was") {
			v.Asking = p.categoryChange(was, next)
			p.showCategories(w, http.StatusOK, v, list, nil)
			return
		}
	default:
		http.Error(w, "Choose what to do with the category.", http.StatusBadRequest)
		return
	}
	err = p.h.finance.SaveTaxCategory(p.r.Context(), p.acct.Workspace.ID, p.acct.User.ID, f("was"), next)
	var inUse *repository.ErrTaxCategoryInUse
	switch {
	case err == nil:
		http.Redirect(w, p.r, TaxCategoriesPath+"?saved=1", http.StatusSeeOther)
	case errors.As(err, &inUse):
		v.Problem = fmt.Sprintf("%s is still used by %s. Give them another tax first, then retire it.", was.Name, countOf(inUse.Products, "product"))
		p.showCategories(w, http.StatusConflict, v, list, nil)
	case errors.Is(err, repository.ErrDuplicate):
		v.Problem = "Nothing was saved. Fix the highlighted fields."
		p.showCategories(w, http.StatusUnprocessableEntity, v, list, map[string]string{"name": "You already have a category with this name."})
	case errors.Is(err, repository.ErrFinanceStale):
		if now, err := p.h.finance.TaxCategories(p.r.Context(), p.acct.Workspace.ID); err == nil {
			list = now
		}
		v.Form = render.TaxCategoryForm{}
		v.Problem = "Nothing was saved. Someone changed this category after you opened the page. This is how it is now; make your change again if you still want it."
		p.showCategories(w, http.StatusConflict, v, list, nil)
	case errors.Is(err, repository.ErrNotFound):
		http.Error(w, "You can't change these settings any more. Nothing was saved. Ask an owner.", http.StatusForbidden)
	default:
		log.Println("❌ save tax category:", err)
		http.Error(w, "The category could not be saved. Please try again.", http.StatusInternalServerError)
	}
}

func countOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// categoryChange says what a change does to the products in the category,
// worked out by the code that prices real sales.
func (p *settingsPage) categoryChange(was, next domain.TaxCategory) []string {
	inline, money := p.saved.Tax().Inline(), currency.For(p.saved.Currency).Cents
	sale := func(c domain.TaxCategory) domain.SaleTotals {
		tax := c.Tax()
		_, t, _ := domain.PriceSale([]domain.PriceLine{{UnitCents: domain.ExampleCents, Quantity: 1, Tax: &tax}}, domain.Discount{}, p.saved.SaleTax)
		return t
	}
	a, b := sale(was), sale(next)
	out := []string{fmt.Sprintf("%s in %s: %s becomes %s.", countOf(was.Products, "product"), was.Name, was.Tax().Treatment(), next.Tax().Treatment())}
	if a.Total != b.Total {
		out = append(out, fmt.Sprintf("For an item priced %s, customers will pay %s instead of %s.", money(domain.ExampleCents), money(b.Total), money(a.Total)))
	} else if a.Tax != b.Tax {
		out = append(out, fmt.Sprintf("For an item priced %s, customers still pay %s, but %s of it is recorded as %s instead of %s.", money(domain.ExampleCents), money(b.Total), money(b.Tax), inline, money(a.Tax)))
	}
	if p.saved.SellsOnline {
		out = append(out, "Your online store uses this too.")
	}
	return out
}

func (p *settingsPage) showCategories(w http.ResponseWriter, status int, v *render.TaxCategoriesView, list []domain.TaxCategory, errs map[string]string) {
	v.ReadOnly = !p.acct.CanChangeFinance()
	for _, c := range list {
		row := render.TaxCategoryRow{ID: c.ID, Name: c.Name, Kind: c.Kind, Treatment: c.Tax().Treatment(), Products: c.Products, Active: c.Active, Was: c.String()}
		if c.Kind == domain.TaxTaxable {
			row.Rate = domain.FormatRate(c.Rate)
		}
		if v.Form.ID == c.ID && len(v.Asking) == 0 { // as typed, to fix
			row.Open, row.Name, row.Kind, row.Rate, row.Title = true, v.Form.Name, v.Form.Kind, v.Form.Rate, c.Name
		} else {
			row.Title = c.Name
		}
		v.Rows = append(v.Rows, row)
	}
	p.h.renderer.RenderStatus(w, status, "tax_categories", &render.RenderData{Title: "Products taxed differently",
		Description: "Reduced, zero-rated and exempt products", Page: "business_settings", Errors: errs,
		Account: accountBar(p.acct), TaxCategories: *v})
}

// taxChoices lists the ways a product can be taxed for its form, or nil for
// a business with no categories, whose forms then don't mention it. chosen
// is a category's id, 0 for the standard rate. A retired category is listed
// only for a product that still has it.
func taxChoices(r *http.Request, list TaxCategoryLister, chosen int) ([]render.TaxChoice, []domain.TaxCategory) {
	acct, ok := AccountFrom(r.Context())
	if list == nil || !ok || acct.Workspace == nil {
		return nil, nil
	}
	categories, err := list(r.Context(), acct.Workspace.ID)
	if err != nil {
		log.Println("❌ tax categories:", err)
		return nil, nil
	}
	tax := acct.Workspace.SaleTax
	inPrice := func(rate float64) float64 { // the rate inside the price, for the margin
		if tax.Inclusive {
			return rate
		}
		return 0
	}
	standard := "Standard rate"
	if tax.Rate > 0 {
		standard += " (" + domain.FormatRate(tax.Rate) + "%)"
	}
	out := []render.TaxChoice{{Label: standard, Selected: chosen == 0, InPrice: inPrice(tax.Rate)}}
	for _, c := range categories {
		if c.Active || c.ID == chosen {
			label := c.Name
			if t := c.Tax().Treatment(); t != label {
				label += " (" + t + ")"
			}
			out = append(out, render.TaxChoice{ID: c.ID, Label: label, Selected: c.ID == chosen, InPrice: inPrice(c.Rate)})
		}
	}
	if len(out) == 1 {
		return nil, categories
	}
	return out, categories
}

// taxFromForm is the category chosen on a product form: nil when the form
// had no such field, and ok false for one that isn't the business's.
func taxFromForm(r *http.Request, list TaxCategoryLister) (chosen *domain.TaxCategory, ok bool) {
	if !r.PostForm.Has("taxCategory") && !r.Form.Has("taxCategory") {
		return nil, true
	}
	id, err := strconv.Atoi(r.FormValue("taxCategory"))
	if err != nil || id < 0 {
		return nil, false
	}
	if id == 0 {
		return &domain.TaxCategory{}, true
	}
	_, categories := taxChoices(r, list, id)
	for i := range categories {
		if categories[i].ID == id {
			return &categories[i], true
		}
	}
	return nil, false
}

// lineTax is how the chosen category taxes a product, nil for standard.
func lineTax(c *domain.TaxCategory) *domain.LineTax {
	if c == nil || c.ID == 0 {
		return nil
	}
	t := c.Tax()
	return &t
}

// TaxReportHandler serves GET /executive/tax: the tax collected at each rate
// in a date range, net of refunds, beside the books (#1536).
type TaxReportHandler struct {
	Renderer *render.Renderer
	Reports  *services.ReportService
	DB       repository.CommerceDB
}

func (h *TaxReportHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanSeeBooks() {
		http.Error(w, "Only an owner or administrator can see reports.", http.StatusForbidden)
		return
	}
	from, to := h.Reports.MonthToDate(r.Context())
	view := render.TaxReportView{}
	status := http.StatusOK
	if q := r.URL.Query(); q.Get("from") != "" || q.Get("to") != "" {
		f, err1 := time.Parse(time.DateOnly, q.Get("from"))
		t, err2 := time.Parse(time.DateOnly, q.Get("to"))
		switch {
		case err1 != nil || err2 != nil:
			view.Error, status = "Enter dates such as 2026-12-01.", http.StatusBadRequest
		case t.Before(f) || t.Sub(f) > (services.MaxReportDays-1)*24*time.Hour:
			view.Error, status = "Choose a start date on or before the end date, at most a year apart.", http.StatusBadRequest
		default:
			from, to = f, t
		}
	}
	view.From, view.To = from.Format(time.DateOnly), to.Format(time.DateOnly)
	view.Presets = rangePresets("/executive/tax", h.Reports.Today(r.Context()), from, to)
	if view.Error == "" {
		report, err := repository.TaxByRate(r.Context(), h.DB, acct.Workspace.ID, from, to)
		if err != nil {
			log.Println("❌ tax by rate:", err)
			http.Error(w, "The report is unavailable right now. Please try again.", http.StatusServiceUnavailable)
			return
		}
		var net int64
		for _, a := range report.Rates {
			row := render.TaxReportRow{Label: a.Treatment(), Net: domain.Dollars(a.Net), Tax: domain.Dollars(a.TaxCents),
				Returned: domain.Dollars(a.ReturnedTax), ReturnedNet: domain.Dollars(a.ReturnedNet)}
			if a.Kind == domain.TaxTaxable && a.Rate == 0 {
				row.Label = "No " + acct.Workspace.Tax().Inline()
			}
			view.Rows = append(view.Rows, row)
			net += a.Net
		}
		view.NetSales, view.Tax = domain.Dollars(net), domain.Dollars(report.Tax())
		view.Ledger, view.Other = domain.Dollars(report.LedgerCents), domain.Dollars(report.OtherCents)
		view.Balanced = report.Balanced()
		view.Unposted, view.UnpostedTax = report.UnpostedSales, domain.Dollars(report.UnpostedCents)
	}
	h.Renderer.RenderStatus(w, status, "tax_report", &render.RenderData{Title: "Tax by rate", Description: "Tax collected at each rate",
		Page: "executive", Account: accountBar(acct), TaxReport: view})
}
