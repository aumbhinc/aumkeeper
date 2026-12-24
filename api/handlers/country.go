package handlers

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// countryChoices lists the countries an owner can choose, or nil while there
// is only one: then no page mentions countries (#1341).
func countryChoices() []render.CountryChoice {
	offered := currency.OfferedCountries()
	if len(offered) < 2 {
		return nil
	}
	out := make([]render.CountryChoice, 0, len(offered))
	for _, c := range offered {
		local := currency.LocalFor(c.Code)
		out = append(out, render.CountryChoice{
			Code: c.Code, Name: c.Name, Money: moneyName(c.Currency),
			Zones:      strings.TrimSpace(local.TimeZone + " " + local.OldTimeZone),
			RegionName: local.RegionName, Regions: local.Regions,
		})
	}
	return out
}

// moneyName is a currency as an owner reads it: "Nepalese rupee (Rs)".
func moneyName(code string) string {
	c := currency.For(code)
	return c.Name + " (" + strings.TrimSpace(c.Symbol) + ")"
}

// countryView fills the Data page's country section.
func (h *DataHandler) countryView(r *http.Request, acct domain.Account, v *render.DataView) {
	ws := acct.Workspace
	choices := countryChoices()
	v.ShowCountry = choices != nil || (ws.Country != "" && ws.Country != currency.DefaultCountry)
	if !v.ShowCountry {
		return
	}
	v.Country = ws.Country
	if v.Country == "" {
		v.Country = currency.DefaultCountry
	}
	v.CountryName = v.Country
	if c, ok := currency.LookupCountry(v.Country); ok {
		v.CountryName = c.Name
	}
	v.Money = moneyName(currency.For(ws.Currency).Code)
	if h.Data == nil {
		return
	}
	state, err := h.Data.CurrencyState(r.Context(), ws.ID)
	if err != nil {
		// Not knowing is not "it can change": offer nothing.
		log.Printf("country section workspace=%d: %v", ws.ID, err)
		return
	}
	v.CurrencyFixed = len(state.Blockers) > 0
	for _, b := range state.Blockers {
		v.FixedBy = append(v.FixedBy, b.Label)
	}
	if v.CurrencyFixed || acct.Role != domain.RoleOwner {
		return
	}
	v.Countries = choices
	v.MustReprice = state.HasAmounts
}

// setCountry changes the business's country and, with it, its currency. It
// is refused once the business holds any amount: AumKeeper never converts an
// amount or writes an old one in a new currency.
func (h *DataHandler) setCountry(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	if acct.Role != domain.RoleOwner {
		http.Error(w, "Only the owner can change the country and currency.", http.StatusForbidden)
		return
	}
	if h.Data == nil {
		http.Error(w, "Business settings are unavailable.", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form.", http.StatusBadRequest)
		return
	}
	code := strings.TrimSpace(r.PostForm.Get("country"))
	if !currency.Offered(code) {
		h.page(w, r, acct, "Choose a country from the list.")
		return
	}
	if code == acct.Workspace.Country {
		http.Redirect(w, r, "/data", http.StatusSeeOther)
		return
	}
	if state, err := h.Data.CurrencyState(r.Context(), acct.Workspace.ID); err == nil && state.HasAmounts && len(state.Blockers) == 0 {
		// Only prices, costs or wages: the owner can enter them again.
		http.Redirect(w, r, RepricePath+"?country="+code, http.StatusSeeOther)
		return
	}
	switch err := h.Data.SetCountry(r.Context(), acct.Workspace.ID, acct.User.ID, code); {
	case errors.Is(err, repository.ErrCurrencyFixed):
		h.page(w, r, acct, "Nothing was changed. This business already has prices or records in "+
			currency.For(acct.Workspace.Currency).Name+"s, and AumKeeper never turns an amount into another currency.")
	case errors.Is(err, repository.ErrNotFound):
		http.Error(w, "Only the owner can change the country and currency.", http.StatusForbidden)
	case err != nil:
		log.Printf("save business country workspace=%d: %v", acct.Workspace.ID, err)
		http.Error(w, "The country could not be saved. Try again.", http.StatusInternalServerError)
	default:
		log.Printf("business country workspace=%d from=%s to=%s", acct.Workspace.ID, acct.Workspace.Country, code)
		http.Redirect(w, r, "/data?saved=country", http.StatusSeeOther)
	}
}
