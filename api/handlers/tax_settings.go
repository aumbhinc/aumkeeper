package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// businessTax is how the signed-in business names its tax (#1339).
func businessTax(r *http.Request) currency.Tax {
	if acct, ok := AccountFrom(r.Context()); ok && acct.Workspace != nil {
		return acct.Workspace.Tax()
	}
	return currency.TaxFor("", "", "")
}

func formatRate(rate float64) string { return strconv.FormatFloat(rate, 'f', -1, 64) }

// exampleRate is the rate shown as an example of what to type.
func exampleRate(r *http.Request) string {
	if s := businessTax(r).SuggestedRate; s > 0 {
		return formatRate(s)
	}
	return "8.25"
}

// taxSettings is the owner's tax page (GET /addorder/tax, #1339): the tax's
// name, the business's registration number and the rate.
func (h *OrdersHandler) taxSettings(w http.ResponseWriter, r *http.Request) {
	acct, ok := h.taxOwner(w, r)
	if !ok {
		return
	}
	tax, err := h.Orders.SaleTax(r.Context(), acct.Workspace.ID)
	if err != nil {
		log.Println("❌ SaleTax error:", err)
		http.Error(w, "Tax settings are unavailable right now. Please try again.", http.StatusServiceUnavailable)
		return
	}
	in := services.TaxSettingsInput{Name: acct.Workspace.Tax().Label(), Number: acct.Workspace.TaxNumber, Inclusive: tax.Inclusive}
	if tax.Rate > 0 {
		in.Rate = formatRate(tax.Rate)
	}
	h.renderTaxSettings(w, r, http.StatusOK, acct, in, nil)
}

// saveTaxSettings saves that page (POST /addorder/tax with settings=1).
func (h *OrdersHandler) saveTaxSettings(w http.ResponseWriter, r *http.Request) {
	acct, ok := h.taxOwner(w, r)
	if !ok {
		return
	}
	in := services.TaxSettingsInput{Name: r.PostFormValue("name"), Number: r.PostFormValue("number"), Rate: r.PostFormValue("rate"),
		Inclusive: r.PostFormValue("inclusive") == "1"}
	_, err := h.Orders.SaveTaxSettings(r.Context(), acct.Workspace.ID, acct.User.ID, acct.Workspace.Country, in)
	var problems services.ValidationErrors
	switch {
	case errors.As(err, &problems):
		h.renderTaxSettings(w, r, http.StatusUnprocessableEntity, acct, in, problems)
	case errors.Is(err, repository.ErrNotFound):
		http.Error(w, "Only the owner can change tax settings.", http.StatusForbidden)
	case err != nil:
		log.Println("❌ SaveTaxSettings error:", err)
		http.Error(w, "The tax settings could not be saved. Please try again.", http.StatusInternalServerError)
	default:
		http.Redirect(w, r, "/addorder/tax?saved=1", http.StatusSeeOther)
	}
}

// taxOwner answers for anyone who may not see the page.
func (h *OrdersHandler) taxOwner(w http.ResponseWriter, r *http.Request) (domain.Account, bool) {
	acct, _ := AccountFrom(r.Context())
	switch {
	case h.Orders == nil:
		http.Error(w, "Tax settings are unavailable right now.", http.StatusServiceUnavailable)
	case acct.Workspace == nil || acct.Role != domain.RoleOwner:
		http.Error(w, "Only the owner can change tax settings.", http.StatusForbidden)
	default:
		return acct, true
	}
	return acct, false
}

func (h *OrdersHandler) renderTaxSettings(w http.ResponseWriter, r *http.Request, status int, acct domain.Account, in services.TaxSettingsInput, errs map[string]string) {
	usual := currency.TaxFor(acct.Workspace.Country, "", "")
	country := acct.Workspace.Country
	if c, ok := currency.LookupCountry(country); ok {
		country = c.Name
	}
	data := &render.RenderData{Title: "Tax settings", Description: "The tax your business charges and prints on invoices",
		Page: "tax_settings", Errors: errs, Account: accountBar(acct)}
	data.TaxSettings = render.TaxSettingsView{
		Saved: r.URL.Query().Get("saved") == "1" && len(errs) == 0,
		Name:  in.Name, Number: in.Number, Rate: in.Rate, Inclusive: in.Inclusive,
		Usual: usual, Country: country,
	}
	if usual.SuggestedRate > 0 {
		data.TaxSettings.Suggested = formatRate(usual.SuggestedRate)
	}
	h.Renderer.RenderStatus(w, status, "tax_settings", data)
}
