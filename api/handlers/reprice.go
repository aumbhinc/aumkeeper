package handlers

import (
	"errors"
	"log"
	"net/http"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// RepricePath is where an owner moves a business that has prices to another
// country's currency by entering every price again (#1530).
const RepricePath = "/data/currency"

// maxRepriceRows is how many amounts one page asks for. A longer catalog is
// moved with the rest as drafts, to price later.
const maxRepriceRows = 1000

var repriceLabels = map[string]string{
	repository.RepricePrice: "Price", repository.RepriceOnline: "Online price", repository.RepriceWholesale: "Wholesale price",
	repository.RepriceCost: "What it costs you", repository.RepricePack: "Pack price", repository.RepricePackWholesale: "Pack wholesale price",
	repository.RepriceTier: "Quantity price", repository.RepriceWage: "Wage",
}

// reprice shows the old amounts beside empty boxes, then the new ones for
// approval, and only then saves. Nothing is stored in between.
func (h *DataHandler) reprice(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	w.Header().Set("Cache-Control", "no-store")
	if acct.Role != domain.RoleOwner {
		http.Error(w, "Only the owner can change the country and currency.", http.StatusForbidden)
		return
	}
	if h.Data == nil {
		http.Error(w, "Business settings are unavailable.", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form.", http.StatusBadRequest)
		return
	}
	ws := acct.Workspace
	country, ok := currency.LookupCountry(r.Form.Get("country"))
	if !ok || !currency.Offered(country.Code) || country.Currency == currency.For(ws.Currency).Code {
		http.Redirect(w, r, "/data", http.StatusSeeOther)
		return
	}
	state, err := h.Data.CurrencyState(r.Context(), ws.ID)
	if err != nil {
		log.Printf("reprice workspace=%d: %v", ws.ID, err)
		http.Error(w, "Your prices can't be read right now. Nothing was changed. Try again.", http.StatusServiceUnavailable)
		return
	}
	if !state.HasAmounts || len(state.Blockers) > 0 {
		// Nothing to enter, or not possible: the Data page says which.
		http.Redirect(w, r, "/data#country", http.StatusSeeOther)
		return
	}
	items, version, err := h.Data.RepriceItems(r.Context(), ws.ID)
	if err != nil {
		log.Printf("reprice workspace=%d: %v", ws.ID, err)
		http.Error(w, "Your prices can't be read right now. Nothing was changed. Try again.", http.StatusServiceUnavailable)
		return
	}
	from, to := currency.For(ws.Currency), currency.For(country.Currency)
	v := render.RepriceView{
		Business: ws.Name, Country: country.Code, CountryName: country.Name,
		OldMoney: moneyName(ws.Currency), NewMoney: moneyName(country.Currency), Example: to.Cents(125000),
		Version: version, DraftUnpriced: r.PostForm.Get("drafts") == "1",
	}
	show := func(status int) {
		h.Renderer.RenderStatus(w, status, "reprice", &render.RenderData{Title: "Enter your prices in " + to.Name + "s",
			Description: "Move your business to another currency", Page: "data", Account: accountBar(acct), Reprice: v})
	}
	posted := r.Method == http.MethodPost
	in := repository.RepriceInput{Country: country.Code, Version: r.PostForm.Get("version"), Cents: map[string]int64{}, DraftUnpriced: v.DraftUnpriced}
	bad := 0
	lastProduct, drafts, unlisted := -1, map[int]bool{}, map[int]bool{}
	for n, item := range items {
		if n >= maxRepriceRows {
			if item.Required() && !unlisted[item.ProductID] {
				unlisted[item.ProductID] = true
				v.NotListed++
			}
			continue
		}
		row := render.RepriceRow{Key: item.Key(), Label: repriceLabels[item.Kind], Old: from.Cents(item.OldCents), Required: item.Required()}
		if item.Detail != "" {
			row.Label += " (" + item.Detail + ")"
		}
		if item.ProductID != lastProduct || item.ProductID == 0 {
			row.Product = item.Name
		}
		lastProduct = item.ProductID
		if posted {
			row.Value = r.PostForm.Get(item.Key())
			cents, given, problem := services.RepriceAmount(to, item.Kind, row.Value)
			switch {
			case problem != "":
				row.Error = problem
				bad++
			case given:
				in.Cents[item.Key()] = cents
				row.New = to.Cents(cents)
				if row.Same = cents == item.OldCents; row.Same {
					v.SameNumber++
				}
			case item.Required() && !drafts[item.ProductID]:
				drafts[item.ProductID] = true
				v.Drafts = append(v.Drafts, item.Name)
			}
		}
		v.Rows = append(v.Rows, row)
	}
	if !posted {
		show(http.StatusOK)
		return
	}
	switch {
	case in.Version != version:
		v.Error = "A price was added or changed since you opened this page. Check the list again. Nothing was changed."
	case bad > 0:
		v.Error = "Fix the highlighted amounts. Nothing was changed."
	case len(v.Drafts)+v.NotListed > 0 && !v.DraftUnpriced:
		v.Error = "Some products have no new price. Enter one, or tick the box to make them drafts. Nothing was changed."
	}
	if v.Error == "" && r.PostForm.Get("edit") == "1" {
		show(http.StatusOK) // back from the review, with what was typed
		return
	}
	if v.Error != "" {
		show(http.StatusUnprocessableEntity)
		return
	}
	if r.PostForm.Get("approve") != "1" {
		v.Review = true
		show(http.StatusOK)
		return
	}
	switch err := h.Data.Reprice(r.Context(), ws.ID, acct.User.ID, in); {
	case errors.Is(err, repository.ErrPricesChanged):
		v.Error = "A price was added or changed just now. Check the list again. Nothing was changed."
		show(http.StatusConflict)
	case errors.Is(err, repository.ErrCurrencyFixed):
		http.Redirect(w, r, "/data#country", http.StatusSeeOther)
	case errors.Is(err, repository.ErrNotFound):
		http.Error(w, "Only the owner can change the country and currency.", http.StatusForbidden)
	case err != nil:
		log.Printf("reprice workspace=%d: %v", ws.ID, err)
		v.Error = "Your prices couldn't be saved. Nothing was changed. Try again."
		show(http.StatusInternalServerError)
	default:
		log.Printf("business repriced workspace=%d from=%s to=%s amounts=%d", ws.ID, from.Code, to.Code, len(in.Cents))
		http.Redirect(w, r, "/data?saved=currency", http.StatusSeeOther)
	}
}
